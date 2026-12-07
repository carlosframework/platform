# Platform push submission Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An instance sends an Apple push notification by `POST /v1/push` on its own control socket. The agent checks the shape and the app's pause, stamps the route and forwards the request to a box-local pusher. The pusher admits only the agent's main process, checks the app's topic grant and the instance's rate, signs an ES256 provider token with the APNs auth key only it can read, sends over HTTP/2 to Apple, and returns Apple's status, `apns-id`, reason and timestamp. No instance holds an Apple credential.

**Architecture:** Seven tasks. Task 1 adds the pusher unit, its user, socket, peer rule and the box report's armed bit. Task 2 is the pusher's configuration: the key and grant files and the provider token. Task 3 is the send pipeline to Apple. Task 4 is the verb at both bind sites, `CARLOS_PUSH` and the agent's pause cache. Task 5 is the pause door and `carlos push`. Task 6 is rastrillo's `push` package, in its own repo. Task 7 is the runbook.

**Tech Stack:** Go 1.26 (`net/http` over unix sockets and HTTP/2 over TLS, `http.HTTP2Config`, `crypto/ecdsa`, `crypto/x509`, `golang.org/x/sys/unix` via `instancectl`), systemd units (socket activation, a `.path` arm, sysusers and tmpfiles, `IPAddressAllow`).

**Spec:** `docs/superpowers/specs/2026-11-20-platform-push-submission-design.md`, revision 1 (DRAFT until reviewed and approved by Paul). Every task reads the sections it names. Builds on `2026-11-12-platform-mail-submission-design.md` and its plan `2026-11-13-platform-mail-submission.md`, merged as `9eec02360`: where this plan says "as the mailer", the code to copy is named.

**Review history (stopping rules apply):** the spec and this plan are reviewed together. **Round 1:** Codex GPT-6-Astra on rev 1 (`b26d155b5`), NOT READY: 2 P1s, 6 P2s, 1 P3 (`docs/superpowers/reviews/CODEX-FINDINGS-platform-push-submission-R1.md`). **Rev 2** (this revision) answers all of them; the spec's Appendix A maps each finding to its change. P1-2 ("the plan must preserve existing gates") is answered here: Tasks 1 and 4 extract before they add. **Round 2:** Astra on rev 2 (`d6f8ae57e`), NOT READY: 1 P1 (the second round in the APNs-connection family, so stopping rule 2 applies and Paul chooses: spec §11 item 5), 2 P2s and a P3, applied in **rev 3**. **Task 2's reload and Task 3's transport keying wait on that choice**; the plan is written to Astra's and this author's recommendation, option (c), and only those two task sections change if Paul picks (a) or (b). A fourth round needs Paul's go.

**Approved by Paul, 2026-11-20** (spec §11: all five rulings as recommended, option (c) for the rule-2 family). The build branch `feat/platform-push-submission` is cut from this design branch's tip (`design/platform-push-submission`), because neither is merged and only Paul lands branches; it carries the approved spec and plan with it.

---

## Global Constraints

- Platform branch `feat/platform-push-submission` from `origin/main`. One commit per task, review fixes as further commits. Subjects under 80 characters, body after a blank line, ending `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. It lands once, through `amadan branch merge -squash`, after CI is green and the whole-branch review approves. rastrillo work goes on its own branch in `amadan.net/rastrillo/rastrillo` (Task 6).
- **One session owns this plan** (stopping rule 7). The finish line is the platform branch merged and rolled, the rastrillo branch merged, and Equipo's first real push (stopping rule 5's switch-on). Status goes on the branch's discussion every 24 hours without a merge (rule 8).
- **Stopping rule 6:** the platform merge is observable on its own: `carlos push status --app equipo` shows the app's pause and which boxes have the pusher armed, the day it rolls. Arming a box turns its line armed.
- **Exact values** (spec §4, §5):
  - verb `POST /v1/push`, bearer `CARLOS_ADMIN_TOKEN`; body at most `8 << 10` bytes; compacted payload at most `4096` bytes; device token non-empty even-length hex, at most 1,024 hex characters (a platform cap, not Apple's: no minimum, no exact length); `collapse_id` at most 64 bytes; `priority` 5 or 10, `background` only 5; `push_type` `alert|background|liveactivity`; `environment` `production|development`;
  - agent bounds: `MaxInFlightPerSocket = 4` (`429 RATE`, `Retry-After: 1`), `MaxInFlight = 16` (`503 PUSHER_UNAVAILABLE`); forward timeout 30 s;
  - pusher: socket `/run/carlos-pusher/pusher.sock`; tmpfiles `d /run/carlos-pusher 0750 root carlos -` and `d /etc/carlos-pusher 0750 root carlos-pusher -`; files `/etc/carlos-pusher/apns.conf` and `/etc/carlos-pusher/AuthKey_<KEYID>.p8`, each `0640 root:carlos-pusher`; static user `carlos-pusher`;
  - rate: per host 5/s burst 50; per key 50/s burst 50; in flight 32; Apple request deadline 15 s;
  - provider token re-minted at 40 minutes, never inside 20; Apple hosts `api.push.apple.com` and `api.sandbox.push.apple.com`, port 443;
  - pause record `apps/<acct>/<app>/push/pause.json`, `{"paused":bool,"by":string,"at":RFC 3339}`, `Retry-After: 300` while paused.
- **Wire-shape changes are additive** (AGENTS.md): `Metrics.PusherArmed` is `omitempty`; the pause record is new; an absent record is "not paused".
- **Never logged** (decision 11): no log line, error string or panic message anywhere in the agent or the pusher carries a device token or payload bytes. Errors that wrap a request say "the request" and never format it.
- A new `carlos` command or subcommand needs its `docs/site/cli.md` heading, its `parity/parity.tsv` row and its `clireg` node in the same branch (`make parity-doc`, `go test . -run 'TestCLIProjection|TestParity'`). New CLI code returns errors, never `log.Fatal` (AGENTS.md "Writing Go here").
- **The code-health ratchet** (`make code-health`; `internal/codehealth/codehealth_test.go:90-131` refuses any increase, with no allowance for call sites). `.amadan/code-health.tsv` caps `internal/host/agent.go` at 3,214 code lines (`:2228`) and `runAgent` at 688 (`:2210`). **Every task that touches `agent.go` or `runAgent` first moves existing code out, so the net count does not rise** (round 1, P1-2): Task 1 moves the box report's `MailerArmed` line (`agent.go:5294`) into `internal/host/submissionreport.go` (`reportSubmission(p)`, which sets both `MailerArmed` and `PusherArmed`); Task 4 moves the mail wiring block in `runAgent` (`agent.go:566-579`) into `internal/host/submissionwiring.go` (`wireSubmission(eb, openDeployStore)`, which wires mail and push), leaving one call. `backend_exec.go` and every other file and function are held to their recorded counts the same way; new code goes in new files (`internal/activator/pushmount.go`). `make code-health` runs before every push, and a raise is never recorded to make room.
- **The binary's size ceiling** (65 MB, Paul 2026-11-14): the pusher adds no dependency (`net/http`, `crypto/ecdsa` and `crypto/x509` are already linked). Check the ceiling test after Task 3.
- Census (AGENTS.md "The census"): overlay name `platform-push-submission`, planned card `docs/superpowers/notes/census-plan-platform-push-submission.md`. Tasks 1, 2, 3, 4 and 5 change in-scope files (`internal/host`, `internal/host/units`, `internal/activator`, `internal/pusher`, `internal/pushsubmit`, `internal/status`, package `.`). Each ends with `make census-card` and `make census-propose NAME=platform-push-submission CLAIMS=<cumulative file>`, so every push of the branch is green.
- Local tests are targeted (`go test ./internal/<pkg>/ -run <Name>`); CI runs the full gate. Sandbox settings in AGENTS.md "Build & test".
- **Every guard is broken on purpose once.** For each test named under "Review Focus", the implementer removes or inverts the guard, runs the test, records the failure in the commit body, and restores it.
- **No production change from this branch.** No `carlos` command that changes state, no box arming. The operator steps at the end are Paul's, with scoped approval.
- UI and copy: Task 5 has a UX pass of the CLI output, then a copy review by Luna (Paul's delegation for this work, 2026-11-20), before its strings are built. The copy deck is `docs/superpowers/plans/platform-push-submission-copy.json`.

## Review Focus

1. **A flat child or a nested instance dialling the pusher socket.** Refused at accept, before a byte is read. Task 1 (`TestPusherPeerRefusesNonAgentPid`, `TestPusherPeerRefusesOtherUid`).
2. **The key reachable from an instance.** `-/run/carlos-pusher -/etc/carlos-pusher` on every template that hides `/run/carlos-control`. Task 1 (`TestPusherPathsHiddenFromEveryTenantTemplate`).
3. **A request whose body names another host or app.** Stamped with the socket's route only. Task 4 (`TestPushVerbStampsSocketRoute`).
4. **An ungranted app or topic, the wrong environment, or a malformed request.** Refused with no call to Apple. Task 3 (`TestPusherPolicyRefusesBeforeApple`), Task 2 (`TestGrantFileRefusals`).
5. **A token or payload in a log line.** Task 3 and Task 4 (`TestPushNeverLogsTokenOrPayload`).
6. **Provider-token churn.** No path mints twice inside 20 minutes. Task 2 (`TestProviderTokenMintBounds`).
7. **Apple's answers reaching the instance unchanged, and a transport failure never reading as 200.** Task 3 (`TestAppleAnswersPassThrough`, `TestResetStreamIsNever200`).
8. **The pause.** Refused before the body is read; lifted on the next serial move. Task 4 (`TestPausedAppRefusedBeforeBody`).

---

## Task overview

| Task | Title | Review (stopping rule 3) | Why | Implementer | Reviewer |
|---|---|---|---|---|---|
| 1 | Pusher unit, user, socket, peer rule, armed bit | **Own review** + census | Security gate (peer rule); root (bootstrap, tmpfiles, sysusers); fleet-wide unit lines | Opus | Astra (census and security) |
| 2 | Key and grant files, provider token | **Own review** + census | Security gate (grants); the key | Opus | Astra |
| 3 | Send pipeline to Apple | **Own review** + census | Security gate (policy before send); production (Apple) | Opus | Astra |
| 4 | Verb at both bind sites, `CARLOS_PUSH`, pause cache | **Own review** + census | Security gate (route stamp, agent-owned variable) | Opus | Astra (census and security) |
| 5 | Pause door and `carlos push` | Branch review | Console door and CLI; operator check copied from an existing door | Sonnet | Opus |
| 6 | rastrillo `push` (cross-repo) | Branch review | Library transport | Sonnet | Opus |
| 7 | Runbook | Branch review | Docs | Sonnet | Opus |
| — | Whole-branch final review (platform) | — | Several interacting invariants | — | Fable (Astra if Fable is limited) |

---

### Task 1: The pusher unit, its user, its socket, the peer rule and the armed bit

**Spec:** decisions 2 and 3; §5 "The unit and its user", "Its network", "Its directories"; §4.3 health; tests 8.1, 8.3, 8.11.

**Files** (mirror the mailer's, file for file):
- Create: `internal/host/units/carlos-pusher.service`, `carlos-pusher.socket`, `carlos-pusher-arm.path` (copy `carlos-mailer.*`, then change: `ConditionPathExists=/etc/carlos-pusher/apns.conf`, `PathExists=/etc/carlos-pusher/apns.conf`, `ListenStream=/run/carlos-pusher/pusher.sock`, `ExecStart=/opt/carlos/carlos pusher serve`, `User=`/`Group=carlos-pusher`, `StateDirectory=` removed (the pusher keeps no state), `MemoryMax=128M`, `GOMEMLIMIT=96MiB`, no `AWS_EC2_METADATA_DISABLED` (no SDK), and `IPAddressDeny=any` with `IPAddressAllow=localhost 17.0.0.0/8` plus Apple's IPv6 ranges (spec §9 item 1)).
- Modify: every unit whose uncommented `InaccessiblePaths=` names `-/run/carlos-mailer` (eleven today: the nine `internal/host/units` templates, `claimunit_template.go:35` and `demo_units/demo.conf:10`; the test's derived set is authoritative). Also update the two tests that restate those lines exactly (round 1, P1-2): the rootfs restatement's dropped-table key (`internal/host/units_rootfs_test.go:71`, whose reason gains "and the pusher's") and the dbread unit's expected line (`internal/host/dbreads_test.go:127`), keeping what each asserts gains `-/run/carlos-pusher -/etc/carlos-pusher`.
- Modify: `internal/host/bootstrap.go`: `tmpfilesConf` (the two lines above, beside the mailer's at `:120-121`), the sysusers conf (`u carlos-pusher - "CARLOS pusher" - /usr/sbin/nologin`, before tmpfiles, as `carlos-mailer`), `privilegedPlan`'s guarded `useradd`, `enabledUnits` gains `carlos-pusher-arm.path` (beside `:202`).
- Create: `internal/pusher/server.go`, `peer.go` (copy `internal/mailer/server.go` and `peer.go`; `NewHandler(send, healthy)`), `server_test.go`, `server_linux_test.go`.
- Create: `pusher_cli.go` (`carlos pusher serve`, box audience, returns errors); `clireg` node; `parity/parity.tsv` row `pusher-serve	box	…`; `docs/site/cli.md` heading.
- Create: `internal/host/pusherreport.go` (`pusherArmed`, a copy of `mailerArmed`, `mailerreport.go:15`). Modify: `internal/status/snapshot.go` (`PusherArmed bool` beside `MailerArmed` at `:47` and `:736`, `json:"pusher_armed,omitempty"`), and, in `agent.go`, the existing `MailerArmed` line at `:5294` replaced by one `reportSubmission(p)` call (net zero; Global Constraints).

**Interfaces:**
- `internal/pusher`: `type Config struct { Listener net.Listener; PeerOK func(net.Conn) error; Handler http.Handler; Logf func(string, ...any) }`; `func Serve(ctx, Config) error`; `func ActivatedListener(getenv, pid) (net.Listener, error)`; `GET /v1/health` answers `200 {"ok":true}` or `503 {"ok":false}`.
- `carlos pusher serve`: takes the socket from systemd, passes `instancectl.EdgeMainPIDPeer()`, refuses to start without `LISTEN_FDS=1`.

- [ ] **Step 1: Failing tests.** `TestPusherPathsHiddenFromEveryTenantTemplate` (derived set: every unit naming `/run/carlos-control` also names both pusher paths, `-`-prefixed; add `/etc/carlos-pusher/apns.conf` to the credential loop in `units_isolation_test.go`); `TestPusherUnitShape` (every directive above, the `UnsetEnvironment` list equal to the mailer's, `IPAddressDeny=any`, the allow-list, no `ReadWritePaths`); `TestTmpfilesPusherLines`, `TestSysusersCreatesPusher`, `TestPrivilegedPlanCreatesPusher`, `TestEnabledUnitsArmPusher`; `TestPusherPeerRefusesNonAgentPid`, `TestPusherPeerRefusesOtherUid`, `TestPusherPeerAdmitsAgent` (real unix socket, injected `PeerOK`); `TestPusherServeRefusesWithoutSocket`; `TestBoxReportsPusherArmed` (no socket false; healthy true; unhealthy false).
- [ ] **Step 2: Run** `go test ./internal/host/ -run 'Pusher' && go test ./internal/pusher/ && go test . -run TestPusherServe`. Expected: FAIL.
- [ ] **Step 3: Implement.** Then `go test . -run TestCLIProjection -update`, the parity row, the cli.md heading, `make parity-doc`.
- [ ] **Step 4: Run** the same, plus `go test ./internal/host/ -run 'Units|Bootstrap|Isolation'`, `go test . -run 'TestCLIProjection|TestParity'`, `go test ./internal/docsite/`, `GOOS=darwin go build ./...`, `GOOS=windows go build ./...`. Expected: PASS.
- [ ] **Step 5: Break each guard once** (Review Focus 1 and 2) and watch it fail.
- [ ] **Step 6: Verify on a dev box** (not production): under the unit's hardening, `systemctl show -p MainPID --value carlos-edge.service` succeeds as `carlos-pusher` (the peer rule needs it), and `getent hosts api.push.apple.com` plus a TLS handshake to it succeed under the allow-list (spec §9 item 1). If resolution fails, stop and report it as a gap for Paul; do not widen the allow-list without review.
- [ ] **Step 7: Census.** `make census-card`; reconcile with the Task 1 section of the planned card; `make census-propose NAME=platform-push-submission CLAIMS=docs/superpowers/notes/census-claims-platform-push-submission.tsv`.
- [ ] **Step 8: Commit** `pusher: unit, user, socket and the agent-only peer rule`. **Step 9: Review** (Astra).

### Task 2: The key and grant files, and the provider token

**Spec:** decisions 4 and 9; §5 "The key", "The grant file", "The provider token"; tests 8.5 (file half), 8.8.

**Files:** create `internal/pusher/config.go`, `config_test.go`, `token.go`, `token_test.go`, `owner_unix.go`, `owner_other.go` (copy `internal/mailer/keys_unix.go`/`keys_other.go`).

**Interfaces:**
- `const ConfPath = "/etc/carlos-pusher/apns.conf"`, `const pusherGroup = "carlos-pusher"`.
- `type Key struct { ID, Team, Env string; Topics []string; priv *ecdsa.PrivateKey }`; `type Grant struct { Account, App, Topic string }`; `type Conf struct { Keys []Key; Grants []Grant }`.
- `func LoadConf(dir string) (*Conf, error)`: reads `apns.conf` and each named `AuthKey_<ID>.p8` in the same directory. Refuses the whole file on: mode not `0640`, owner not root, group not `carlos-pusher` (test seam `ownerCheck`, as `keyOwnerCheck`); a line other than `key`, `grant`, a comment or blank; a key ID not ten uppercase alphanumerics; a team ID not ten uppercase alphanumerics; an environment other than `production|development`; a topic that is not a bundle ID (`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`, and not itself ending `.push-type.liveactivity`); a `.p8` that is missing, not PEM `PRIVATE KEY`, not PKCS #8, or not P-256; two keys sharing an (environment, topic); a grant for a topic no key carries; a grant whose account is not a sqid shape or whose app is not a valid app name; more than 16 keys or 1,000 grants. **No error string carries file contents beyond the line number and the field name.**
- `func (c *Conf) Granted(acct, app, bundle string) bool`; `func (c *Conf) KeyFor(env, bundle string) (*Key, bool)`.
- **Key identity** is (key ID, team ID, SHA-256 of the `.p8` bytes); the `Tokens` stay with it across reloads (round 1, P2-4). **Ruled by Paul, 2026-11-20: option (c) (spec §11 item 5):** the transport (Task 3) is keyed by the whole connection configuration, `connKey{identity, env, sorted topics}`, built by one function `connKeyOf(Key)` that is the only way to obtain a transport; any change to it gets a new transport and closes the old one's connections. `TestConnectionFollowsConnKey` drives a fake APNs server that fixes each connection's topics when it opens and refuses others, through grant-only, topic-added, topic-removed, key-replaced and environment-changed reloads.
- `type ConfWatch` reloads when either file's mtime, size or inode changes (polled every 5 s and on `SIGHUP`); a failed reload refuses every send (`503 PUSHER_UNAVAILABLE`) and fails health until a reload succeeds, as `mailer.credState` does. One `ALERT` line a minute at most.
- `type Tokens struct` per key, with a mutex held across a mint so concurrent callers wait for one mint and share it: `func (t *Tokens) Get(now) (string, error)` mints when there is none or the current one is at least 40 minutes old; `func (t *Tokens) Expired(now, tok string) (string, bool)` re-mints only if `tok` is the current token and it is at least 20 minutes old (Apple's `ExpiredProviderToken`), else returns the current token and false. The JWT: base64url `{"alg":"ES256","kid":<ID>}` . base64url `{"iss":<team>,"iat":<unix>}` . base64url of `r||s`, each left-padded to 32 bytes.

- [ ] **Step 1: Failing tests.** `TestGrantFileRefusals` (a case per refusal above, each refusing the whole file); `TestGrantFileAcceptsEquipo` (the runbook's exact file with a generated test key); `TestKeyForPicksByEnvAndTopic` (production only gives `ENVIRONMENT_NOT_ARMED` for development); `TestLiveActivityTopicFollowsBundle`; `TestConfReloadOnChangeAndRefusalOnBadReload`; `TestProviderTokenVerifies` (verify with `ecdsa.Verify` over the signing input, header and claims exact); `TestProviderTokenMintBounds` (a fake clock: reuse under 40 minutes, re-mint at 40; `Expired` re-mints at 25 minutes, refuses at 10, and a second `Expired` with the old token does not re-mint again; 50 concurrent first `Get`s mint once); `TestReloadKeepsUnchangedKeyState` (a grant-only edit and three `SIGHUP`s mint nothing and keep the transport; a changed `.p8` mints anew and closes the old transport); `TestConfErrorsCarryNoKeyBytes` (load a corrupt `.p8`, the error holds no PEM text).
- [ ] **Step 2–4:** Run (FAIL), implement, run (PASS). Test keys are generated in the test (`ecdsa.GenerateKey`); none is committed (the gitleaks gate).
- [ ] **Step 5: Break each guard once** (Review Focus 4's file half, 6).
- [ ] **Step 6: Census.** **Step 7: Commit** `pusher: key and grant files, and the provider token`. **Step 8: Review** (Astra).

### Task 3: The send pipeline to Apple

**Spec:** decisions 7, 8, 9 and 11; §4.1, §4.2, §5 "The connection", "Headers", "Policy before sending", "Logs"; tests 8.4 (pusher half), 8.5, 8.6 (rate half), 8.7, 8.9.

**Files:** create `internal/pushsubmit/proto.go` (the wire both sides share: `Request`, `SendRequest` = `Request` + `Account`, `App`, `Host`; `Answer{Status int; APNsID, Reason string; Timestamp int64; Code string}`; the codes and limits; `func (r Request) Validate() (compactPayload []byte, code string)`), `internal/pushsubmit/proto_test.go`; `internal/pusher/send.go`, `apns.go`, `rate.go` (copy `internal/mailer/rate.go`), and their tests; modify `pusher_cli.go` to build the pipeline.

**Interfaces:**
- `type APNs interface { Push(ctx, env string, key *Key, token string, req pushsubmit.SendRequest, payload []byte) (status int, apnsID, reason string, ts int64, err error) }`. Production `apnsClient`: **one `*http.Transport` per key identity**, never per environment alone (round 1, P1-1: Apple binds a connection to the key that first authenticated on it), the base URL by the key's environment (`ForceAttemptHTTP2: true`, `TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}`, `HTTP2: &http.HTTP2Config{SendPingTimeout: 60 * time.Second, PingTimeout: 15 * time.Second}`, `IdleConnTimeout: 0`), base URLs as constants, a 15 s context per request, `POST /3/device/<token>`, headers per spec §5, response body read up to 4 KiB and parsed as `{"reason","timestamp"}`.
- `type Pipeline struct` with `ServeHTTP` for `POST /v1/send`: decode (body limit), `Validate`, `Granted` (`403 TOPIC_NOT_ALLOWED`), `KeyFor` (`403 ENVIRONMENT_NOT_ARMED`), host bucket then key bucket (`429 RATE`, `Retry-After: 1`), in-flight 32 (`503 PUSHER_UNAVAILABLE`), conf broken (`503 PUSHER_UNAVAILABLE`), `Tokens.Get`, `APNs.Push`; on `403 ExpiredProviderToken`, `Tokens.Expired` and, if it re-minted, one retry; on an `ExpiredProviderToken` that comes back after that retry or that `Expired` would not re-mint, on `403 InvalidProviderToken|MissingProviderToken`, on `429 TooManyProviderTokenUpdates`, or on a transport error with no answer: `503 APNS_UNAVAILABLE` with `Retry-After: 60` and an `ALERT` line; **every other answer from Apple, `5xx` included, is `200` with Apple's answer** (spec decision 8, round 1 P2-3). `PUSHER_UNAVAILABLE` carries `Retry-After: 5`.
- A transport error after the request was written is `503`, never `200` (spec §4.2).
- One log line per send: `push acct=<a> app=<p> host=<h> topic=<t> type=<y> prio=<n> env=<e> bytes=<n> apns_id=<id> status=<s> reason=<r> ms=<n>`.

- [ ] **Step 1: Failing tests.** Against a fake APNs server (`httptest.NewUnstartedServer`, `EnableHTTP2 = true`, `StartTLS`, the client trusting its cert): `TestPusherPolicyRefusesBeforeApple` (each refusal, the fake counting zero requests); `TestHeadersSentToApple` (exact headers, path, body bytes equal to the compacted payload, `authorization` verifying); `TestAppleAnswersPassThrough` (`200`, `410 Unregistered` with timestamp, `400 BadDeviceToken`, `400 DeviceTokenNotForTopic`, `429 TooManyRequests`, `413 PayloadTooLarge`, `500`, `503`); `TestExpiredProviderTokenRetriesOnce` (and `503` when it comes back, or when the token is too young to re-mint); `TestKeysUseTheirOwnConnections` (two keys armed, alternating sends; the fake binds each connection to the first `kid` it sees and answers `403 UnrelatedKeyIdInToken` to any other, so the test fails if a connection is shared); `TestProviderTokenFailuresAre503`; `TestResetStreamIsNever200` (the fake closes the connection after reading the body); `TestAppleTimeoutIs503`; `TestHostAndKeyBuckets` (fake clock, boundaries and `Retry-After`); `TestOneConnectionReused` (twenty sends, the fake sees one connection); `TestPushNeverLogsTokenOrPayload` (pusher half: a distinctive token and payload, every captured line searched, including refusals and Apple errors); `TestValidateRules` in `pushsubmit` (a case per §4.1 rule, including `background` with priority 10, a `liveactivity` topic without its suffix and the reverse, an odd-length token, 4097 compacted bytes, a payload that is a JSON array).
- [ ] **Step 2–4:** Run (FAIL), implement, run (PASS). Check the binary size ceiling test.
- [ ] **Step 5: Break each guard once** (Review Focus 4, 5, 7).
- [ ] **Step 6: Census.** **Step 7: Commit** `pusher: send to Apple, policy first, Apple's answer back`. **Step 8: Review** (Astra).

### Task 4: The verb at both bind sites, `CARLOS_PUSH` agent-owned, and the pause cache

**Spec:** decisions 1, 6 (agent half) and 10; §4.1–§4.3; tests 8.2, 8.4 (agent half), 8.6 (pause half), 8.9 (agent half), 8.10.

**Files:** create `internal/pushsubmit/verb.go`, `forward.go` (copy `internal/mailsubmit/verb.go` and `forward.go`), `verb_test.go`, `forward_test.go`; create `internal/activator/pushmount.go` (the `Push` and `PushPaused` fields' helpers) and modify `controlMount` (`backend_exec.go:2836`: the `nil` condition gains `&& b.Push == nil`, and one `pushsubmit.Mount` line) and `agentOwnedNames` (`:2857`, `CARLOS_PUSH`) and the `agentOwnedVars` set/unset lines; modify `internal/moves/envreport.go` (`AgentOwnedVars` gains `CARLOS_PUSH`); create `internal/host/pushpause.go` (a cache modelled on `internal/host/mailswitch.go`: keyed by `(acct, app)`, read through the deploy store, `MarkStale` on every serial move in `fastTick` beside the mail switch's, last known value kept on a read error, absent means not paused, and a never-read app treated as not paused with one log line per app) and `internal/host/submissionwiring.go`; in `runAgent`, the mail wiring block at `agent.go:566-579` is replaced by one `wireSubmission` call that wires mail as before and push beside it (net decrease; Global Constraints).

**Interfaces:**
- `func Mount(mux *http.ServeMux, rt registry.Route, tokenReader func() (string, error), fwd Forwarder, paused func(acct, app string) bool)`, in this order: bearer (constant-time over SHA-256, as `mailsubmit.Mount`); pause (`429 PAUSED`, `Retry-After: 300`) before the body is read; per-socket and global in-flight; body decode with `http.MaxBytesReader` at `8 << 10`; `Validate`; stamp; forward; pass through only the pusher's shapes (`200` with a `status`, or a known code), else `503 PUSHER_UNAVAILABLE`.
- `CARLOS_PUSH=submit` is set when `haveControl && b.Push != nil`, and removed otherwise, on every launch path that sets `CARLOS_MAIL`.

- [ ] **Step 1: Failing tests.** `TestPushVerbStampsSocketRoute` (a body with `account`, `app` and `host` fields; the forwarder sees the socket's route); `TestPushVerbBearer` (missing, wrong, empty token file); `TestPausedAppRefusedBeforeBody` (a body reader that fails the test if read); `TestPushVerbInFlightBounds`; `TestPushVerbPassesOnlyPusherShapes`; `TestPushNeverLogsTokenOrPayload` (agent half); `TestPushMountedAtBothBindSites` (flat and nested listeners each answer `POST /v1/push`); `TestCarlosPushIsAgentOwned` (a tenant-supplied value stripped; set only with the socket bound) and the existing `TestAgentOwnedVarsAreMovesBoxOwned` extended; `TestPushPauseCache` (absent, paused, resumed after `MarkStale`, a read error keeps the last value, a never-read app with an unreachable store is not paused and logs once); `TestWireSubmissionKeepsMail` (the extraction changes nothing for mail: the existing mail wiring tests pass unchanged).
- [ ] **Step 2–4:** Run (FAIL), implement, run (PASS). `make code-health`.
- [ ] **Step 5: Break each guard once** (Review Focus 3, 5, 8).
- [ ] **Step 6: Census.** **Step 7: Commit** `control socket: POST /v1/push, stamped and forwarded to the pusher`. **Step 8: Review** (Astra).

### Task 5: The pause door and `carlos push`

**Spec:** decision 6; §7 step 3; §11 item 3.

**Files:** create `push_cli.go` (`carlos push status|pause|resume --app <a>`, customer audience for `status`, operator for `pause` and `resume`, as `email`'s nodes at `mail_cli.go:208`); `internal/console/apipush.go` (`GET /api/cli/apps/{account}/{app}/push`, `POST .../push/pause`, `POST .../push/resume`); `routedecls.go` entries beside `:1297`; `parity/parity.tsv` rows `push-status` and `push-pause`; `docs/site/cli.md` section "carlos push"; the copy file `internal/console/pushcopy.go`.

**Behaviour:**
- `pause` and `resume` admit a console operator by `principalPlatformOperator` (`internal/console/domainpolicy.go:148`), write `apps/<acct>/<app>/push/pause.json` with the operator's address and the time, bump the serial, and write an audit row as `email pause` does. A non-operator gets the operator refusal `email pause` gives, reworded through the copy deck.
- `status` answers the pause, who set it and when, and, for each box hosting a route of the app (the box reports' `RouteVersions`, as `apisubmission.go:420` collects `submissionBox`), whether its pusher is set up (armed). It does not show grants, and says so: the console cannot read them (decision 4), so "set up" never means "this app can send" (round 1, P2-7). The pause line is the **configured** state; it says "not paused", never "on" or "ready". The docs say a pause normally reaches the boxes within seconds, that a box that cannot read it keeps sending until it can, and that disarming is the box-local brake (round 2, P2-3).
- [ ] **Step 1: UX pass** of `carlos push status` output (lead with the state: `Push: not paused` or `Push: paused by <who> at <when>`, then one line per box `box-a  set up` or `box-b  not set up: …`, then one line saying which Apple app identifiers an app may use is not shown here), at 80 columns.
- [ ] **Step 2: Copy review by Luna** of `docs/superpowers/plans/platform-push-submission-copy.json` (drafted with this plan and reviewed in the plan's copy round; any string added in the build goes back to Luna before it ships).
- [ ] **Step 3: Failing tests.** `TestPushPauseOperatorOnly`, `TestPushPauseWritesRecordAndBumpsSerial`, `TestPushStatusShowsArmedBoxes`, `TestPushStatusUngrantedAppSaysGrantsNotShown` (an app with no grant on an armed box: `set up` and the PPS-C12 line, never a readiness claim), `TestPushStatusIsConfiguredPause` (the console answers `paused` from the record as soon as it is written, whatever the agents have read), the parity and CLI projection tests, `TestPushCLIReturnsErrors`.
- [ ] **Step 4–5:** Implement, run (PASS), `make parity-doc`, `go test ./internal/docsite/`.
- [ ] **Step 6: Census** (package `.` changes). **Step 7: Commit** `carlos push: status, and an operator's pause and resume`.

### Task 6: rastrillo `push` (cross-repo)

**Spec:** decision 10; §4; test 8.12. Repo `amadan.net/rastrillo/rastrillo`, branch `feat/push-submit` from `origin/main`. Mirror `mail/submit.go` and `mail/fromcarlos.go` (commit `11044699`, released in v0.36.0).

**Files:** create `push/push.go`, `push/submit.go`, `push/logged.go`, `push/fakecontrol_test.go`, `push/submit_test.go`, `push/push_test.go`; `CHANGELOG.md`.

**Interfaces:**
- `type Notification struct { DeviceToken, Topic, PushType string; Priority int; CollapseID string; Expiration *time.Time; APNsID string; Environment string; Payload json.RawMessage }`.
- `type Result struct { Status int; APNsID, Reason string; Timestamp time.Time }` with `func (r Result) TokenGone() bool` (`410` `Unregistered` or `ExpiredToken`, `400` `BadDeviceToken` or `DeviceTokenNotForTopic`) and `func (r Result) Delivered() bool`.
- `type Sender interface { Push(ctx, Notification) (Result, error) }`. `*RefusalError{Status int; Code string; RetryAfter time.Duration}` with `Temporary()`.
- `func FromCarlos(logger) (Sender, error)`: `CARLOS_PUSH=submit` gives `Submit(socket, token)`; otherwise an error (no silent fallback). `func Logged(logger)` for loopback and staging only, which logs metadata and never the token or payload.
- `Submit` validates §4.1 before the round trip, retries a platform `503` at most twice, each no sooner than its `Retry-After` and only if that still falls inside the caller's deadline; never retries `429`; **never retries any answer from Apple** (a `200` envelope, `5xx` included: that is the app's queue's decision, with Apple's longer wait); and holds itself to four requests in flight.
- [ ] Steps: failing tests (`TestFromCarlosChoosesSubmitOnlyOnCarlosPush`, `TestSubmitMapsEveryAnswer`, `TestSubmitRetries503HonoursRetryAfter` (and gives up when `Retry-After` passes the deadline), `TestSubmitNeverRetriesAppleAnswers`, `TestSubmitNeverRetries429`, `TestTokenGone`, `TestLoggedNeverLogsTokenOrPayload`, `TestValidateMatchesPlatform`), implement, `make ci`, break each guard once, commit, push, describe, Opus review, tag after merge (`v0.38.0` or the next free minor).

### Task 7: The runbook

**Files:** create `docs/pusher-runbook.md`, from `docs/mailer-runbook.md` §3–§6 and spec §5, with the operator steps below written out in full, the grant file format, rotation, disarming, "after a platform roll" (restart the pusher), and the never-logged rule. Link it from `docs/site/cli.md`'s "carlos push" section. Commit `docs: the pusher runbook`.

---

## Operator steps (Paul, by hand, after the platform release is rolled; scoped approval first)

Scope for approval: the box or boxes that host Equipo's routes (list them with `carlos instances --app equipo`), in the carloku deployment. Changes: two files in `/etc/carlos-pusher` on each. No AWS resource, no IAM, no cost. Cleanup: "Disarm" below.

1. **Keep the key off every repository and chat.** Download the `.p8` once from Apple's portal to `~/oficina-keys/AuthKey_NS36T57NS4.p8` on the Mac (`chmod 600`; `~/oficina-keys` is already where Oficina keeps keys outside any repository). Apple will not let it be downloaded again, so this copy is the backup; a password-manager copy as well is wise. It cannot go straight to the box: the portal downloads to the browser's machine.
2. **On each Equipo box**, in an **interactive** Session Manager shell (never Run Command, whose parameters are stored), first check that session logging will not record the paste (the account's Session Manager preferences: no S3 or CloudWatch session logging, or input not logged), then check `ls -ld /etc/carlos-pusher` shows `drwxr-x--- root carlos-pusher` (the release created it). On the Mac, `pbcopy < ~/oficina-keys/AuthKey_NS36T57NS4.p8`. On the box:

   ```sh
   stty -echo; sudo install -m 0640 -o root -g carlos-pusher /dev/stdin /etc/carlos-pusher/AuthKey_NS36T57NS4.p8; stty echo
   ```

   Paste, press Enter, then Ctrl-D. Clear the clipboard (`pbcopy </dev/null`).
3. **Then the grant file**, which arms the box (its existence starts the socket), with Equipo's account sqid from `carlos apps`:

   ```sh
   printf 'key NS36T57NS4 9U4A84C4WK production works.oficina.equipo\ngrant %s/equipo works.oficina.equipo\n' '<sqid>' \
     | sudo install -m 0640 -o root -g carlos-pusher /dev/stdin /etc/carlos-pusher/apns.conf
   ```

4. **Check:** `systemctl is-active carlos-pusher.socket` is `active`; within five minutes `carlos push status --app equipo` shows the box armed; `sudo journalctl -u carlos-pusher --no-pager | tail` shows the key loaded and no `ALERT`.
5. **First push:** Paul's TestFlight Equipo, once its slice 2 server is deployed: a merge card arrives as a notification.

**Disarm a box:** `sudo rm -f /etc/carlos-pusher/apns.conf && sudo systemctl stop carlos-pusher.socket carlos-pusher.service`, then `sudo rm -f /etc/carlos-pusher/AuthKey_NS36T57NS4.p8` (for any key: `sudo sh -c 'rm -f /etc/carlos-pusher/AuthKey_*.p8'`, so the glob is expanded by root, who can read the directory; a glob outside `sudo` is expanded by a user who cannot). Then `sudo ls -la /etc/carlos-pusher` must list no `.p8` and no `apns.conf`. Revoke the key in Apple's portal only if it may have leaked.

## Census cards

Planned card: `docs/superpowers/notes/census-plan-platform-push-submission.md`. Claims file at build time: `docs/superpowers/notes/census-claims-platform-push-submission.tsv`. The census reviewer is Astra (the other family from a Claude author); the verdict is recorded on #280 with the reviewer and the tip.

## P3 follow-ups

- Round 1 P3-9 / round 2 P3-4: template counts say eleven everywhere; the test's derived set stays authoritative (done in rev 3).
- Copy: Luna's round 3 text for PPS-C11 says "pause record" and "disarming", which the brief's house rules list as not product words. Recheck with Luna in Task 5's copy step, in the layout it ships in.
