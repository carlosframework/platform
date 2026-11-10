# `carlos system group` (roll tool port) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Port `scripts/region-group-roll.py` and `scripts/region-group-probe.py` into `carlos system group <verb>` with exact behaviour parity, a provider-neutral engine and an AWS adapter, then retire the scripts.

**Architecture:** `internal/grouproll` is the core (journal, lock, deciders, engine, box protocol, floor) and imports no AWS SDK. `internal/grouprollaws` implements the core's `Group` and `Box` interfaces with the AWS SDK and the Session Manager plugin. The CLI leaves live in `system_group.go` under the existing `systemGroupCommand()`.

**Tech Stack:** Go, aws-sdk-go-v2 (autoscaling, ec2, ssm, new: elasticloadbalancingv2), `internal/release` (`Store`, `GetSystemPointer`), `golang.org/x/sys/unix` for the pseudo-terminal, MinIO for integration tests.

**Spec:** `docs/superpowers/specs/2026-11-09-group-roll-verb-design.md` (rev 3.1). Plan rev 3.1 applies Astra round 3's P1, P2 and P3 fixes without a fourth round (unreviewed). Rev 3 applies Astra rounds 1 and 2 (`~/.cache/group-roll-go/ASTRA-R1.md`, `ASTRA-R2.md`); round 2's repeated families were cut or refused up front, not fixed again (spec rev 3 note). Read it and the script before any task; the script at the merge of `held-floor-sha-map` is the parity target.

## Global Constraints

- Parity: every behaviour not in spec §7's table (V1-V7) matches the script decision for decision. When the spec and the script disagree on something outside §7, the script wins and the spec gets a fix.
- Bounds copied verbatim: `WAIT=900s`, `DRAIN_TRIES=3`, `DRAIN_BOUND=3600s`, `EDGE_STOP_BOUND=120s`, `CANCEL_BOUND=300s`, session local bounds `prepare 360, apply 990, rollback 990, drain 3690, edge-stop 210, fence-clear 60, drain-cancel 390`, default 15 s; `TERMINATE_RETRIES=2`, `TERMINATE_SETTLE=120s`, `TERMINATE_PENDING=600s`; exit freshness `0 <= age <= 5s`; readiness age `<= 60s`; publication margin 2 s; `EDGES_MAX_AGE=900s`, `EDGES_SKEW=60s`; output cap 4 MiB; status body cap 8192 bytes; drain body cap 1 MiB; journal cap 64 MiB; the 65,536-byte cap applies only to the small state files (`active-v2.json`, `provider-observation.json`, `provider-divergence.json`; script `State.read`, `:656-661`), never to journal rows, which hold drain bodies up to 1 MiB.
- Regexes verbatim from the script: `SHA`, `IID`, `TX`, `EDGES_KEY`, `BUCKET`, `HOST_NAME`, and every pattern in `validate_config`.
- The core never imports `github.com/aws/...`; each new core file is added to `regionHACoreFiles` in `region_ha_boundary_test.go` in the commit that creates it.
- Linux/Darwin-only files carry `//go:build linux || darwin` with a `_other.go` sibling returning `errUnsupportedSystem`. Before every push: `GOOS=darwin GOARCH=arm64 go build ./... && GOOS=windows GOARCH=amd64 go build ./...`.
- Operator copy: each slice's strings are reviewed with the copy-review skill BEFORE they are written into any implementation or docs file (Task 1 Step 0 for the core table, Task 5 Step 0 for the plan/status slice, Task 13 for the rest, before Tasks 7, 9 and 10 start). The approved source is the script's `TEXT` table plus the new refusals, ported into `internal/grouproll/text.go`; no new user-facing string is invented outside that table, and Task 13's copy review is the only place strings change.
- Local tests: changed packages only, with `-run`; full suite once before the branch review (memory: local verification budget). Scratch under `$TMPDIR`.
- Commit subjects under 80 characters. One amadan task per plan task on the branch, advanced as each closes.
- Command registry: every task that adds a `clireg` leaf adds its rows to `parity/parity.tsv` (status `cli-only`, audience operator) and runs `make parity-doc` in the same commit, so `TestCLIProjection` and `internal/parity` stay green; the leaf's usage text is in the copy review of Task 13 before any release.
- Census: every task that adds files to the root binary's closure appends its units to the branch's census proposal (`make census-propose`); Task 14 gets the reviewer's verdict.

## Review Focus

1. A machine whose clock is off by minutes: freshness and readiness ages use the local clock against box-published times; a skewed clock must refuse (as the script does), never pass. Test in Task 5.
2. Ctrl-C or a killed process mid-call: the journal has an `intent` with no `response`; the next verb must treat it as dispatched-uncertain, never as not-sent. Test in Task 7's simulation (deaths at every boundary, including inside a provider write).
3. A second operator account (or machine) with a config for the same group starts `roll` while another account's transaction has the member parked: preflight must refuse on shape (`min != max`) before any write. Test in Task 5 (`TestPreflightRefusesForeignTransactionShape`).
4. An AWS profile that resolves through SSO with an expired token: the first describe fails as `api` and nothing is written to the group. Test in Task 3.
5. A Session Manager plugin missing from `PATH` or of a version that prints a different session banner: `plan` reports it as a refusal, and no writing verb gets past preflight. Test in Task 4.

---

### Task 1: Config, journal format 2, state and the local lock

**Files:**
- Create: `internal/grouproll/config.go`, `journal.go`, `state.go`, `state_unix.go` (`//go:build linux || darwin`), `state_other.go`, `text.go`
- Test: `internal/grouproll/config_test.go`, `journal_test.go`, `state_test.go`

**Interfaces:**
- Produces: `type Config struct{...}` with the script's keys (JSON tags identical; `state_dir` is parsed and validated but not used, spec V4) and `func LoadConfig(path string) (Config, error)`; `type Journal`, `func (j *Journal) Add(kind string, fields map[string]any) (Row, error)`, `func (j *Journal) Last(kind string, match map[string]any) (Row, bool)`; `type State`, `func OpenState(c Config, readonly bool) (*State, error)`, `func (s *State) Lock() (unlock func(), err error)`, `func (s *State) Create(header Header) (*Journal, error)`, `func (s *State) Load(tx string, readonly bool) (*Journal, error)`, `func (s *State) ActiveID() (string, error)`, `func (s *State) Finish() error`, `func ResolveStateDir(env func(string) string) (string, error)` (`$XDG_STATE_HOME/carlos/group`, else `$HOME/.local/state/carlos/group`; called once by the CLI leaf before the environment is isolated, Task 3, and passed down; no override flag); `type Refusal struct{Key string; Args map[string]string}` and `func Text(key string, args ...string) string`.

- [ ] **Step 0: Copy review** of the script's `TEXT` table and the new refusal strings (root, on a box, Windows, profile identity, plugin version, state directory), through the copy-review skill; `text.go` is written only from the approved file.
- [ ] **Step 1: Write failing tests.** `TestConfigMatchesScriptValidation`: a table of every accept/refuse case in `scripts/region_group_roll_test.py` and `region_group_held_test.py` config tests plus the `held-floor-sha-map` keys; each refusal is `config_invalid`. `TestJournalFormat2Golden`: two fixed rows encode to the bytes in `testdata/journal-format2.golden` (header has `"format":2`, times are integer milliseconds). `TestJournalRefusesDamage`: truncated last line, duplicate key, `NaN`, a bad `previous`, a bad `hash`, `seq` gap, over 64 MiB → `record`. `TestStateRefusesUnsafe`: state dir 0755, owned by another uid, a symlinked ancestor, a group-writable ancestor → `unsafe_state`. `TestStateIgnoresScriptFiles`: a directory holding a script `active.json` and `<tx>.jsonl` is invisible to `ActiveID`, and `Load` of a `.v2.jsonl` whose header lacks `"format":2` → `record` (V4). `TestResolveStateDir`: `XDG_STATE_HOME` set → under it; unset → under `HOME`; relative or empty `HOME` → refusal. `TestJournalLargeRow`: a 74,000-byte drain response row round-trips. `TestLockRefusesSecondWriter`: a second `Lock()` in another process → `busy`.
- [ ] **Step 2: Run** `go test ./internal/grouproll -run 'TestConfig|TestJournal|TestState|TestLock'` — FAIL (undefined).
- [ ] **Step 3: Implement.** Canonical encoding in one function `encodeRow(map[string]any) []byte`: keys sorted, no spaces, integers only (refuse floats), HTML escaping off. Group directory `hex(sha256(group_arn))[:32]` under the resolved state directory, files `<tx>.v2.jsonl`, `active-v2.json`, `group.lock` (`flock(LOCK_EX|LOCK_NB)`), `provider-observation.json`, `provider-divergence.json`, plan logs `plan-<hex>.log`. File checks as `private_file` with the owner = euid (V1). Port `TEXT` verbatim.
- [ ] **Step 4: Run** the same command — PASS.
- [ ] **Step 5: Commit** `grouproll: config, journal format 2 and the group lock`.

### Task 2: The box protocol

**Files:**
- Create: `internal/grouproll/box.go`
- Create: `internal/grouproll/testdata/remote-commands.golden.json` (generated once by `scripts/grouproll-golden/remote_commands.py`, which imports the script and calls `AWS.remote_command` with fixed nonces; committed with its output)
- Test: `internal/grouproll/box_test.go`

**Interfaces:**
- Produces: `func RemoteCommand(verb string, a BoxArgs, nonce string) (string, error)`; `type BoxStatus` (fields of `group_maintenance_verbs.go:245-301`, unknown fields kept in `Raw map[string]any`); `func ParseFramed(text, nonce, verb string) (BoxResult, error)` covering `drain_output` (exit 124 → `Uncertain{Timeout:true}`), `edge_stop_output`, the `drain-cancel` exit-1 detail, and the 8192-byte JSON decode; `type Box interface { Run(ctx context.Context, iid, verb string, a BoxArgs, onSession func(id string)) (BoxResult, error); CancelSession(ctx context.Context, id string) error }` (the engine journals `session-opened` from `onSession` and calls `CancelSession` after an uncertain timeout, as `Operator.call` does at `:1180-1202`).

- [ ] **Step 1: Failing tests.** `TestRemoteCommandGolden`: every golden case matches byte for byte. `TestRemoteCommandMatchesDocumentPattern`: each output matches the regex in `infra/modules/region-group-operator-document/tool-pattern.txt`. `TestParseFramed`: two frames → `remote`; END code `124` on drain → uncertain; over-cap body → `remote`; the drain report is the last `{"v":1,...}` line.
- [ ] **Step 2: Run** `go test ./internal/grouproll -run 'TestRemoteCommand|TestParseFramed'` — FAIL.
- [ ] **Step 3: Implement** as `remote_command` and the three parsers; shell quoting must reproduce `shlex.quote`.
- [ ] **Step 4: Run** — PASS.
- [ ] **Step 5: Commit** `grouproll: framed box commands, byte-identical to the script`.

### Task 3: The AWS adapter's group calls

**Files:**
- Create: `internal/grouprollaws/config.go`, `group.go`, `phase.go`
- Modify: `go.mod`, `go.sum` (add `github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2`)
- Test: `internal/grouprollaws/group_test.go`, `phase_test.go`, `config_test.go`

**Interfaces:**
- Consumes: Task 1 `Config`, `Refusal`.
- Produces in core `internal/grouproll/provider.go`: `type Phase string` (`Serving, Parking, Parked, Returning, ReturnHeld, Leaving, Absent, Unknown`); `type GroupView struct{Name, ARN, Deployment, Region string; Minimum, Desired, Maximum int; Members map[string]Member; Template map[string]any; TargetGroups []string}` with `Member{Phase Phase; Raw string; Healthy bool}`; `type Activity struct{ID, Kind, Status string; Time int64}`; `type Group interface { Describe(ctx) (GroupView, error); Targets(ctx, arn string) (map[string]string, error); Hook(ctx) (Hook, error); Online(ctx, iid string) (bool, error); Activities(ctx, iid string) ([]Activity, error); Membership(ctx, iid string) (row MemberRow, found bool, err error); Instance(ctx, iid string) (InstanceState, error); TemplateRelease(ctx, tpl map[string]any) (string, error); SetMinimum(ctx, n int) (WriteResult, error); RaiseDesired(ctx, n int) (WriteResult, error); Park(ctx, iid string) (WriteResult, error); Unpark(ctx, iid string) (WriteResult, error); Terminate(ctx, iid string) (WriteResult, error) }`. `Membership` is the member's own Auto Scaling row (group name, template, raw state, phase, health), which the probe reconciles against `Describe`; `Instance` is EC2 existence for `close-lost`. `WriteResult{Activity string; Uncertain bool; Response any}`.
- Produces in adapter: `func New(ctx, c grouproll.Config) (*Adapter, error)`; `func MapPhase(state string) grouproll.Phase`.

- [ ] **Step 1: Failing tests.** `TestMapPhaseTotal`: every state in the spec §5.2 table maps as listed; `"Warmed:Pending"` → `Unknown`. `TestIsolatedEnvironment` (runs the adapter constructor in a subprocess): with `AWS_ACCESS_KEY_ID`, `AWS_PROFILE=other`, `AWS_DEFAULT_PROFILE=other`, `AWS_ENDPOINT_URL=http://127.0.0.1:1`, `AWS_ENDPOINT_URL_AUTO_SCALING=…`, `AWS_CONTAINER_CREDENTIALS_FULL_URI=…` set, and a shared config whose profile has `endpoint_url = http://127.0.0.1:1`, the resolved credentials are the profile's static keys, every client's resolved endpoint is the AWS regional one, and `os.Environ()` afterwards holds only the allow-list plus `AWS_IGNORE_CONFIGURED_ENDPOINT_URLS=true`, `AWS_EC2_METADATA_DISABLED=true`, `AWS_PROFILE=<profile>`. `TestProfileIdentityRule` (spec §4): accepted — static keys; `sso_session` profile; assume-role with `role_session_name` over static keys; a two-link chain where both links name `role_session_name`. Refused before any call — any `credential_source`; `credential_process`; `web_identity_token_file`; assume-role without `role_session_name` at any link of the chain. `TestProfileFromAllowedFile`: a profile present only in the file named by `AWS_CONFIG_FILE` validates and loads (validation and loading get the same explicit file lists). `TestCallerJournaled`: the `sts:GetCallerIdentity` `UserId` is journaled in the `begin` row. `TestExpiredSSOIsAPIRefusal` (Review Focus 4). `TestWriteShapes` (SDK middleware capture, no network): `Park` sends `ShouldDecrementDesiredCapacity=true` for exactly that iid; `Terminate` sends `ShouldDecrementDesiredCapacity=false` and refuses (`h4`) unless a fresh describe shows the member `Standby` and `desired == minimum`; `RaiseDesired` refuses unless `desired <= n <= maximum`; no method can lower desired. `TestActivitiesKinds`: "Moving EC2 instance out of Standby", "to Standby", "into Standby", "Terminating EC2 instance" classified as the script; a description naming another iid is ignored. `TestTemplateRelease`: gzip and plain user data; zero or two `CARLOS_RELEASE=` lines → `api`. `TestTargetsDuplicatePort`: two registrations with different states → `unknown`. `TestInstanceNotFound`: an empty filtered response → `not-found`; a CLI error is never absence.
- [ ] **Step 2: Run** `go test ./internal/grouprollaws -run .` — FAIL.
- [ ] **Step 3: Implement** `func IsolateEnvironment(profile string) error` (called by the CLI leaf before anything else: `os.Clearenv`, then the spec §4 allow-list and the three fixed values), then `awsconfig.LoadDefaultConfig` with `WithSharedConfigProfile(c.Profile)`, `WithRegion(c.Region)`, IMDS disabled, `RetryMaxAttempts=1`, 2 s connect and read timeouts; resolve the two shared-file lists once (before `IsolateEnvironment`); pass them to `awsconfig.LoadSharedConfigProfile` as `func(o *awsconfig.LoadSharedConfigOptions) { o.ConfigFiles = cfg; o.CredentialsFiles = creds }` (for the rule, walking `SourceProfileName` to the end), and to `LoadDefaultConfig` as `awsconfig.WithSharedConfigFiles(cfg)` and `awsconfig.WithSharedCredentialsFiles(creds)`: the same two lists for both.
- [ ] **Step 4: Run** — PASS.
- [ ] **Step 5: Commit** `grouprollaws: Auto Scaling, ELB and EC2 calls behind the Group interface`.

### Task 4: The Session Manager transport

**Files:**
- Create: `internal/grouprollaws/session.go`, `pty_linux.go`, `pty_darwin.go`, `pty_other.go`
- Test: `internal/grouprollaws/session_test.go`, `internal/grouprollaws/testdata/fakeplugin/main.go`

**Interfaces:**
- Consumes: Task 2 `RemoteCommand`, `ParseFramed`, `Box`.
- Produces: `func (a *Adapter) Run(ctx context.Context, iid, verb string, args grouproll.BoxArgs, onSession func(id string)) (grouproll.BoxResult, error)` and `CancelSession`, with `var _ grouproll.Box = (*Adapter)(nil)` in `session.go`. `onSession` is called synchronously when the session id is seen; if the engine's journal write inside it fails, the engine records the failure and, once `Run` returns, raises it as `record` and cancels the session by id before anything else; `func (a *Adapter) CancelSession(ctx, id string) error` (`ssm:TerminateSession`).

- [ ] **Step 1: Failing tests** using a fake plugin binary built in `TestMain` and put first on `PATH`: `TestSessionReadsFrame`; `TestSessionBoundKillsGroup` (the fake ignores SIGTERM and forks a child; at the bound both are gone, error is uncertain-timeout, the session id seen was reported to the observer); `TestSessionOutputCap` (4 MiB + 1 → `remote`); `TestPluginMissing` (Review Focus 5: `PATH` without it → `remote` refusal naming the plugin); `TestSessionStartArgs` (the StartSession request carries the config's `document`, the target iid and `{"command":[<RemoteCommand>]}`). `TestPluginArgs`: the fake plugin records argv and env; argv is `AWS_SSM_START_SESSION_RESPONSE <region> StartSession <config profile> <request json> <resolved ssm endpoint>`; the response JSON with `TokenValue` is only in the child's environment variable `AWS_SSM_START_SESSION_RESPONSE`; no argv element, log line or journal row contains the token; the endpoint equals the SDK's resolution for the region (an `aws-cn` region gives the `.amazonaws.com.cn` host); env holds no ambient keys. `TestPluginVersionFloor`: a fake plugin printing a version below the floor → `remote` refusal at `plan`. The floor is the version `awscli/customizations/sessionmanager.py` checks before using the environment handoff, copied with a comment naming the CLI commit.
- [ ] **Step 2: Run** `go test ./internal/grouprollaws -run 'TestSession|TestPlugin'` — FAIL.
- [ ] **Step 3: Implement.** Call `ssm.StartSession`, then exec `session-manager-plugin AWS_SSM_START_SESSION_RESPONSE <region> StartSession <c.Profile> '<request json>' <endpoint from the ssm client's resolver>` with the isolated environment plus `AWS_SSM_START_SESSION_RESPONSE=<response json>`, on a fresh pty (`Setsid`), stdin the pty slave left open and silent, read the master until frame or bound; at the bound `kill(-pgid, SIGKILL)` then reap.
- [ ] **Step 4: Run** — PASS; also `GOOS=darwin GOARCH=arm64 go build ./... && GOOS=windows GOARCH=amd64 go build ./...`.
- [ ] **Step 5: Commit** `grouprollaws: run framed box verbs through Session Manager`.

### Task 5: Engine reads, `plan` and `status` (first merge: visible on dev)

**Files:**
- Create: `internal/grouproll/engine.go` (the `Operator` equivalent: `call`, `snapshot`, `identity`, `readiness`, `preflight`), `plan.go`, `status.go`
- Create: `system_group.go`; Modify: `system_roles.go:122-130` (add the new leaves to `systemGroupCommand()`), `parity/parity.tsv` (rows for `system group plan` and `system group status`), regenerated `parity/cli.tsv` and `docs/parity.md` (`make parity-doc`), `docs/site/cli.md` (the `system group plan` and `status` entries, AGENTS.md:423)
- Test: `internal/grouproll/fake_test.go` (the Go port of the script's `Fake`), `plan_test.go`, `system_group_test.go`

**Interfaces:**
- Consumes: Tasks 1-4.
- Produces: `type Engine struct{...}`; `func NewEngine(c Config, g Group, b Box, s *State, clock func() time.Time, sleep func(time.Duration), out io.Writer, attendedBy string) *Engine`; `func (e *Engine) Plan(ctx, iid, sha string) (ok bool, err error)`; `func SavedStatus(j *Journal) map[string]any`; `func runSystemGroup(verb string, args []string) int`; the fake `newFake(t, n int) *fake` that later tasks extend.

- [ ] **Step 0: Copy review** of the two `docs/site/cli.md` entries and the `plan`/`status` usage text, before they are written.
- [ ] **Step 1: Failing tests.** Port every `test_plan*`, `test_status*`, `test_stale_and_racing_readiness`, `test_publication_lag_and_two_second_margin`, `test_readiness_clock_starts_at_first_response_*`, `test_live_*` parsing test. Add `TestPreflightRefusesForeignTransactionShape` (Review Focus 3: the fake group has `minimum = N-1` and another member parked, as another account's transaction leaves it; `roll`, `replace` and `remove` refuse `shape` with no write and the journal closes `preflight-refused`). `TestSkewedClockRefuses` (Review Focus 1: box `started_at` 3 minutes ahead of the local clock → `admission`). `TestCLIRefusesRootBoxWindows`: euid 0 → `root` text adapted per Task 13; `/etc/carlos/host.env` present (injected path) → refused; positional args → usage error; missing `--config` → usage error; no console session is ever opened (the console client constructor is a nil func in the test and must not be called).
- [ ] **Step 2: Run** `go test ./internal/grouproll ./ -run 'TestPlan|TestStatus|TestReadiness|TestSkewed|TestCLIRefuses|TestCLIProjection' && go test ./internal/parity` — FAIL.
- [ ] **Step 3: Implement** the script's `snapshot`, `identity`, `readiness`, `preflight`, `plan`, `saved_status` and `main`'s argument rules.
- [ ] **Step 4: Run** — PASS. Cross-compile check.
- [ ] **Step 5: Commit** `carlos system group: plan and status` (with the parity rows and regenerated files).
- [ ] **Step 6: Merge A.** Whole-change review for Tasks 1-5 (one Astra pass: Task 3 touches termination), census card, CI green, merge under the standing rule for inert operator verbs. Then, read-only and only with Paul's dev go: `carlos system group plan --config <dev ie config> --member <iid> --to-sha256 <current sha>` from an operator machine; it must print the same refusals as the script's `plan` on the same group.

### Task 6: The deciders and golden fixtures

**Files:**
- Create: `internal/grouproll/classify.go`, `terminate.go`
- Create: `scripts/grouproll-golden/record.py` (wraps `classify` and `terminate_decision`, runs the roll, held and probe suites and the simulation with `REGION_GROUP_ROLL_SIM_SEEDS=3000`, writes distinct cases), `internal/grouproll/testdata/golden/classify.jsonl`, `terminate.jsonl`
- Test: `internal/grouproll/classify_test.go`, `terminate_test.go`

**Interfaces:**
- Produces: `type Facts struct{...}` (every key `decision_facts` builds, with `Phase Phase` in place of the raw state and `Readiness string` defaulting to `"unknown"`); `type Decision struct{Action, Reason string; Delay time.Duration}`; `func Classify(f Facts) Decision`; `type TerminateFacts struct{...}`; `func TerminateDecision(f TerminateFacts) Decision`.

- [ ] **Step 1: Run the recorder** on `main` after `held-floor-sha-map` merged: `python3 scripts/grouproll-golden/record.py --out internal/grouproll/testdata/golden`. Expected: two files, each case with raw facts and the decision; record the case counts in the commit body.
- [ ] **Step 2: Failing tests.** `TestClassifyGolden` (map raw states with `grouprollaws.MapPhase` through a test-only copy of the table to keep the core free of the adapter, plus a test in the adapter that the two tables are equal); `TestTerminateGolden`; `TestTerminateEveryCombination` (the >30,000-row grid with the script's `expected` oracle ported).
- [ ] **Step 3: Run** `go test ./internal/grouproll -run 'TestClassify|TestTerminate'` — FAIL.
- [ ] **Step 4: Implement** both deciders branch for branch from the script.
- [ ] **Step 5: Run** — PASS. **Commit** `grouproll: classify and terminate deciders, golden from the script`.

### Task 7: The roll engine, the simulation and the mutations

**Files:**
- Create: `internal/grouproll/roll.go` (roll, resume, rollback, return, abandon, close-lost, prepare, mutation, verify, alert, divergence), `sim_test.go`, `mutation_test.go`
- Modify: `system_group.go`, `parity/parity.tsv` + `make parity-doc`, `docs/site/cli.md` (leaves `roll`, `resume`, `rollback`, `return`, `abandon`, `close-lost`)
- Test: `internal/grouproll/roll_test.go`

**Interfaces:**
- Consumes: Tasks 1-6.
- Produces: `func (e *Engine) Roll(ctx, iid, sha, tx string) error`, `Resume(ctx, tx string) error`, `Rollback(ctx, iid, tx string) error`, `Return(ctx, tx string) error`, `Abandon(ctx, tx string) error`, `CloseLost(ctx, tx string) error`; the simulation `type simulation` with `func runSeed(seed int64, classify func(Facts) Decision) (coverage map[string]int, err error)`.

- [ ] **Step 1: Failing tests.** Port every roll test in `region_group_roll_test.py` (Task 12's ledger lists them) into `roll_test.go` against the fake. Port `Simulation`: `TestSeededSimulation` (seeds from `GROUPROLL_SIM_SEEDS`, default 200; with 50 or more seeds, coverage of `describe-error, diverged, failed, provider-return, death, resume, admission-drop, admission-recovery, loss:exit, phase:ReturnHeld, phase:Returning, phase:Serving` each > 0); deaths include a kill between `intent` and the provider call and between the provider call and `response` (Review Focus 2). `TestSimulationMutations`: the five classifier mutants (complete, abandon, ignore hook, terminated-pass, minimum-in-hold) each fail within 50 seeds with the script's assertion text. `TestRequiredMutations`: the script's ten source mutations as executor hooks (`decrement=false`, permit before Standby, blind desired reset, exit on timeout, ignored lock, and the rest of the list at `region_group_roll_test.py:2621`), each failing its named scenario.
- [ ] **Step 2: Run** `go test ./internal/grouproll -run 'TestRoll|TestSeeded|TestSimulationMutations|TestRequiredMutations'` — FAIL.
- [ ] **Step 3: Implement** the script's `Operator` paths for roll in Go, decision execution only in `resume` and `returnMember` loops.
- [ ] **Step 4: Run** — PASS; then once: `GROUPROLL_SIM_SEEDS=3000 go test ./internal/grouproll -run TestSeededSimulation` and record wall time and coverage in the commit body.
- [ ] **Step 5: Commit** `grouproll: roll, resume, return and rollback with the seeded simulation`.

### Task 8: The floor and the SHA mapping

Starts only after `held-floor-sha-map` merges (stopping rule 4).

**Files:**
- Create: `internal/release/systemlookup.go`; `internal/grouproll/floor.go`
- Test: `internal/release/systemlookup_test.go`, `internal/grouproll/floor_test.go`

**Interfaces:**
- Produces: `func ReleaseForArtifact(ctx, store Store, pub ed25519.PublicKey, channels []string, platform, sha string) (version string, err error)` in `internal/release` (errors: `ErrUnknownArtifact`, `ErrAmbiguousArtifact`, verification errors from `GetSystemPointer`); `func (e *Engine) Floor(ctx, kind string, version string) (rule string, err error)`.

- [ ] **Step 1: Failing tests.** `TestReleaseForArtifactGolden` with `scripts/testdata/router-pointer-golden.json` and `.pub`: Current hit, History hit, unknown, two versions, scoped key, wrong channel. Port every floor test of `region_group_held_test.py` (`floor_*`, `release_*`), including: unreadable edges file → refuse (`floor_error`), never DR-4; stale edges file ignored; `ha_take` absent → DR-4 reason; SHA pin below floor; `roll --to-sha256` mapped release differs from prepare's `version` → `release_mismatch`.
- [ ] **Step 2: Run** `go test ./internal/release -run TestReleaseForArtifact && go test ./internal/grouproll -run TestFloor` — FAIL.
- [ ] **Step 3: Implement**; the floor reads edges files and pointers through `release.Store` on the config's buckets.
- [ ] **Step 4: Run** — PASS. **Commit** `grouproll: the held-requests floor from signed release pointers`.

### Task 9: Replace, remove and cancel-drain

**Files:**
- Create: `internal/grouproll/depart.go` (start, depart, drain, pre-action, lock sweep, edge stop, stop-and-terminate, watch, summary, cancel-drain, `check_remove`)
- Modify: `system_group.go`, `parity/parity.tsv` + `make parity-doc`, `docs/site/cli.md` (leaves `replace`, `remove`, `cancel-drain`)
- Test: `internal/grouproll/depart_test.go`; extend `sim_test.go`, `mutation_test.go`

**Interfaces:**
- Consumes: Tasks 1-8.
- Produces: `func (e *Engine) Depart(ctx, iid, kind, tx string) error` (`kind` is `replace` or `remove`), `func (e *Engine) CancelDrain(ctx, iid, tx string) error`.

- [ ] **Step 1: Failing tests.** Port every depart test of `region_group_held_test.py`. Extend the simulation with replace and remove runs (`TestSeededDepartSimulation`) and audits: desired never lowered except by Park of the header iid; `Terminate` only after a `drained` row of this transaction, a `pre-action-checked` row, an `edge-stopped` row with `MainPID=0`, and an empty second sweep; `Unpark` of a failed drain only when the last status showed `drain.state=known` and no running move. Mutants that must fail: terminate with decrement; terminate before edge stop; skip the second sweep; unpark on unknown drain status; restore desired before the terminate check.
- [ ] **Step 2: Run** `go test ./internal/grouproll -run 'TestDepart|TestCancelDrain|TestSeededDepart|TestDepartMutations'` — FAIL.
- [ ] **Step 3: Implement** from the script, `terminate_decision` driving every post-intent pass.
- [ ] **Step 4: Run** — PASS; one 3,000-seed depart run recorded in the commit body.
- [ ] **Step 5: Commit** `grouproll: replace, remove and cancel-drain`.

### Task 10: The probe

**Files:**
- Create: `internal/grouproll/probe.go`; Modify: `system_group.go`, `parity/parity.tsv` + `make parity-doc`, `docs/site/cli.md` (branch `probe` with leaves `start`, `resume`, `status`, `abandon`, `close-lost`, each accepting only `probe` journals; the roll leaves keep refusing them, `journal_kind`); Test: `internal/grouproll/probe_test.go`

**Interfaces:**
- Produces: `func (e *Engine) Probe(ctx, iid string) error`, `func (e *Engine) ProbeResume(ctx, tx string) error`; journal kind `probe`.

- [ ] **Step 1: Failing tests:** `TestProbeLeavesKindIsolation` (each probe leaf refuses a roll journal and each roll leaf refuses a probe journal, as the test at `region_group_probe_test.py:471` does); port all `region_group_probe_test.py` tests (status-only sessions, `read_only` refusal for any other verb, the member's own instance row overriding membership, `unchanged`).
- [ ] **Step 2: Run** `go test ./internal/grouproll -run TestProbe` — FAIL. **Step 3: Implement** as a wrapper over `Group` and `Box` that refuses writes outside the probe's set. **Step 4: Run** — PASS. **Step 5: Commit** `grouproll: the Standby observation probe`.

### Task 11: (cut in rev 3)

The cross-machine claim is cut (spec §8). Serialization is Task 1's local lock and the card's one-account rule; Task 5's `TestPreflightRefusesForeignTransactionShape` pins the shape backstop. No infra change.

### Task 12: The parity ledger, the boundary and integration

**Files:**
- Create: `internal/grouproll/testdata/parity-ledger.tsv`, `internal/grouproll/testdata/python-tests.txt` (the `def test_` names of the three Python files, generated once and committed; frozen at the port's merge), `internal/grouproll/parity_test.go`, `internal/grouproll/integration_minio_test.go`
- Modify: `region_ha_boundary_test.go` (core files listed), `internal/provision/region_group_guards_test.go` (run `region_group_document_test.py` also against the Go builder through a small `go run` shim)

- [ ] **Step 1: Failing tests.** `TestParityLedgerComplete`: every name in `python-tests.txt` has a ledger row (while the Python files exist, a second check fails if they hold a name the list lacks); every Go test a row names exists in the package (`go test -list`). `TestCoreHasNoAWS` is the existing boundary test with the new files. `TestEndToEndNoAWSEnvironment`: with every `AWS_*` unset, `plan`, `roll`, `replace` and `remove` run to completion against the fake `Group` and `Box` and MinIO (edges files, locks, pointers).
- [ ] **Step 2: Run** `go test ./internal/grouproll -run 'TestParity|TestEndToEnd' && go test . -run TestRegionHACoreImportsNoAWS` — FAIL until the ledger is filled.
- [ ] **Step 3: Fill the ledger**; each "does not apply" row carries a reason tied to a V-row of spec §7.
- [ ] **Step 4: Run** — PASS. **Commit** `grouproll: parity ledger, boundary and MinIO end to end`.

### Task 13: Copy review of the remaining strings and the runbook (runs before Task 7)

- [ ] **Step 1:** Before Task 7 starts: the `docs/site/cli.md` entries and usage text for every remaining leaf, and the runbook copy, through the copy-review skill; Tasks 7, 9 and 10 write only approved strings.
- [ ] **Step 2:** The runbook page for `carlos system group` (from the §25 runbook branch if merged, else a new `docs/site` page), through the same review.
- [ ] **Step 3:** `go test ./internal/grouproll ./ -run 'Text|Usage'` — PASS (golden usage output updated). **Commit** `grouproll: reviewed operator copy and runbook`.

### Task 14: Branch review, census and merge B

- [ ] **Step 1:** Full local suite once: `go test ./...` (scratch under `$TMPDIR`), both cross-compiles.
- [ ] **Step 2:** Whole-branch review, Astra (`codex exec -m gpt-6-astra -c model_reasoning_effort="high" … < /dev/null`), brief from `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`, max three rounds; Fable as the second reader on Tasks 7 and 9 (termination).
- [ ] **Step 3:** `make census-card`, `make census-propose NAME=group-roll-verb CLAIMS=…`, the other-family reviewer's verdict on #280.
- [ ] **Step 4:** Re-merge main, CI green on the tip, `amadan branch merge carlos/platform <branch> -expect <full sha> -squash -message "$(cat msgfile)"`. The verb is inert; release and the witnesses are Paul's steps.

### After merge (not tasks of this plan; each needs Paul's go)

1. A release. No infra apply.
2. Dev parity witnesses (spec §11 step 4): W1, W2, W4 (with the refused remove), one probe, one `cancel-drain` after a forced drain failure, from an operator machine other than the operator host. Compare journals and summaries with the script's runs.
3. Retirement branch, first commit: move the text, `remote_command` framing and session transport that `scripts/region_group_frames.py` (`:9-12`) and `scripts/region-group-fault/client.py` (`:14-15`, `:33-44`) import from the script into `region_group_frames.py`; run `region_group_fault_test.py` with the script moved aside. Then: delete `scripts/region-group-roll.py`, `scripts/region-group-probe.py`, `region_group_roll_test.py`, `region_group_held_test.py`, `region_group_probe_test.py`; point the document test at the Go builder only; update `TestRegionGroupHeldPythonGuards` and every CI entry naming the deleted files; update the runbook.
