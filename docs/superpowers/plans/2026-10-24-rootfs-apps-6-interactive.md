# Rootfs apps Plan 6: interactive sessions (`carlos run -it`, `carlos console`) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A member types into a live terminal on one instance (`carlos run -it --app shop --instance shop.example.com -- bin/rails console`, or `carlos console` for the manifest's declared `console` process). The session runs inside the instance's namespace and slice. It is refused unless the app allows interactive sessions, and it is audited and bounded.

**Architecture:** The CLI opens a WebSocket to the console. The console admits the session on the instance record, then writes a grant signed with the release key into the bucket. The box that owns the instance sees the record, verifies the grant, and dials out to the console's box door. The console joins the two connections. On the box, the agent allocates a pseudo-terminal and starts a new one-shot unit, `carlos-instance-tty@` or its rootfs twin, through the control service. The unit's trampoline receives the terminal's far end over its stdin socket and runs the command on it as the controlling terminal. The terminal is never opened by path inside any namespace: every instance template hides `/dev/pts`.

**Tech Stack:** Go 1.26; `golang.org/x/net/websocket`, which is in the already-required `golang.org/x/net v0.56.0` (`go.mod:28`), so `go.mod` does not change; `golang.org/x/sys/unix` for the terminal ioctls and termios; systemd 257 units; the existing instance-control service.

**Spec:** `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md` rev 5, §5.10 and correctness rule C9; §5.11 and C10 for the JIT opt-in's reach into sessions. The run design (`docs/superpowers/specs/2026-10-08-carlos-run-design.md` rev 4) is the base this extends. Read both. The series map and shared contract are in `docs/superpowers/plans/2026-10-24-rootfs-apps-0-index.md`.

## Review dispositions (Astra R1)

Findings from `CODEX-FINDINGS-ROOTFS-PLANS-R1.md` that this plan owns, each checked against the plan's text and the code first.

- **Finding 10: accepted.** Checked: `interactiveHub.live` holds a marker live only once its id is in the hub, and Task 10 wrote the marker (step 4) before registering (step 5), so a second admission in that gap read the first marker as dead and replaced it, and both sessions went on to register. Fixed with the first remedy offered: the session is reserved in the hub before the grant and the admission, `live` counts a reserved id as held, a failed admission releases the reservation (no audit row, no ended mark), and `activate` follows a successful admission. Tests pause between the record publication and the registration, with the second client arriving before and after its own pre-upgrade check. Task 10.
- **Finding 11: accepted.** Checked: `runs.ChunkBytes` is 262,144 (`internal/runs/runs.go:35`) and the chunker sends whole chunks (`chunker.go:118-133`), while Task 2's `Send` refused any payload over `MaxFrame - 1` (65,535 bytes). Fixed with a bounded run-specific frame size, not fragmentation: `interactive.RunMaxFrame = 1 + RunChunkHeader + runs.ChunkBytes` (262,157 bytes), used only on the run relay's connection at both ends (`DialFrame`, `SendFrame`, and the box run door's `MaxPayloadBytes`); sessions keep `MaxFrame`. One chunk is one frame, so the console still holds at most one chunk per relay. Tests carry a full 262,144-byte chunk and refuse one byte more. Tasks 2 and 16.
- **Finding 12: accepted.** Checked: `RunPick` refuses an empty boot (`internal/provision/run.go:133-136`), `launchable` refuses a record whose `BootID` is not `w.boot` (`internal/host/runexec.go:327`), and `w.boot` is `newBootID()`, the agent process's own id (`internal/host/runs.go:77-83, 368`), while `recordIncarnation` names the instance's life. Task 16 named a "hello" it never defined and took the incarnation from it. Fixed: the relay's first frame is a defined `RunHello{Schema, Run, Box, Boot}`; the console's pickup CAS uses the hello's box and boot; the console acknowledges a landed CAS (`RunPicked`) or says it did not (`not-picked`); the box starts nothing until it has the acknowledgement and has read the record back naming its own box and boot. Incarnation stays out of the hello and is checked as today. Task 16.
- **R11 (Paul's ruling, spec rev 5 §5.11): taken in, no new code here.** An interactive session of a release that declares `jit` runs without `MemoryDenyWriteExecute`, like every other process of that release. The rootfs `/tty` start goes through Plan 2's rootfs start path (D3), so it gets Plan 2's JIT rendering and effective-property check with no Plan 6 code; Task 6 adds a test that pins it, and Task 16's fleet runs use the cmd role, which Plan 2 covers.

String IDs added or changed: none. Every new sentence in these fixes is a box or console diagnostic, or an existing row (RFS-6-C32 for the lost race, `runs.InterruptedLost` for a relay lost after pickup).

### Cross-plan changes

- **Plan 2** (R11): its JIT rendering and the effective `MemoryDenyWriteExecute` check must sit in the shared rootfs start path that `resolveRootfsLaunch` serves, so they apply to `RoleTTY` as well as `RoleCmd`, `RoleWorker` and the web roles; Task 6's `TestRootfsTTYStartFollowsTheReleasesJIT` consumes whatever name Plan 2 gives the drop-in.
- **The index**, shared contract: `interactive.RunMaxFrame` and `RunHello` are Plan 6's names; nothing else in the series uses the relay.

## Review dispositions (Astra R2)

Findings from `CODEX-FINDINGS-ROOTFS-PLANS-R2.md` that touch this plan, checked against Plan 2's start path first.

- **Finding 1: accepted (consumer).** Checked: the tty unit name is reused across sessions, and a session's end removes its jit drop-in through Plan 2's stop path, so a non-jit session after a jit one was the same stale-load case. Plan 2 Task 5's owed reload covers the tty start with no Plan 6 code (the rootfs `/tty` start is Plan 2's start path, D3); Task 6 adds `TestRootfsTTYNonJITSessionAfterAJITOneReloads` on Plan 2's `loadedJIT` model so the tty role cannot drift.
- **Finding 5 (consumer): taken in.** Task 16 Step 5 marks RFS-3-C28 `struck` under the gate's rule (Plan 1 Task 1) instead of deleting it.

String IDs added or changed: none.

---

## Contract deviations

1. **A role and two templates of its own, not the cmd unit.** The index row for this plan says "the box's pty cmd unit", and the brief suggested reusing `carlos-instance-cmd@` and Plan 2's `carlos-instance-rootfs-cmd@`. That cannot work against the code, for three reasons:
   - The spec allows a session "beside any `carlos run`" (§5.10). A unit name is one per role per instance (`instancectl.UnitName`, `internal/instancectl/names.go:103`), so a run and a session on one instance need two roles.
   - The cmd template's stdio is two listener files (`carlos-instance-cmd@.service:37-38`). A session needs one bidirectional stdin socket instead.
   - The cmd role's executable sources (`cmd-app`, `cmd-live`, merge ruling M4, `names.go:84-87`) must not be repointed by a second one-shot starting beside it.

   This plan adds `instancectl.RoleTTY = "tty"`, `UnitPrefixTTY = "carlos-instance-tty@"`, `UnitPrefixRootfsTTY = "carlos-instance-rootfs-tty@"` and the sources `tty-app` and `tty-live`. The new templates are the cmd templates outside named lines, and a test holds them there. They carry the same namespace block, byte for byte, so the index's "one restated namespace block" rule still holds.
2. **`TemporaryFileSystem=/dev/pts:ro` in both namespace blocks, settled (index decision 5).** Plan 2 already carries the line in the rootfs block, after `TemporaryFileSystem=/dev/mqueue:ro`, and its rootfs probe already proves it with `pts-private` through `ptsPrivate(e probeEnv)` (Plan 2 deviation 8, Task 7). This plan adds the same line, at the same place, to the binary block of every binary instance template and the binary probe, and calls Plan 2's `ptsPrivate` from the binary probe's checks (Task 5). It does not edit the rootfs block.
3. **How the agent tells the control service a row is rootfs: Plan 2's `/cmd` fields (index decision 13).** A rootfs start on `POST /cmd` carries `runtime=rootfs&image=<staged path>&version=<v>&digest=<hex>` and either `process=<name>` or a JSON body `{"argv": [...]}` (at most 64 KiB; exactly one of the two), which `parseRequest` reads into `request.runtime` and `request.image` (`instancectl.StagedImage{Path, Version, Digest, Process, Argv}`); the client verb is `Client.CmdRootfs(ctx, host, memoryMax, img StagedImage)`. `POST /tty` takes exactly the same fields (Task 6), with `process=console` for `carlos console` and the argv body for `carlos run -it -- <args>`, and its client verb is `Client.TTYRootfs(ctx, host, memoryMax, img StagedImage)`. `resolveRootfsLaunch` gives `RoleTTY` the `RoleCmd` rule (a declared process other than `web`, or an argv). The agent's tenant launch file for a rootfs session is Plan 2's schema 2 (`Process: "console"` or `"cmd"`, no argv).
4. **`carlos run` on fleet boxes rides this plan's door (Paul's ruling R7).** Task 16 carries a non-interactive `carlos run` to fleet boxes over the same box-dials-the-console door, and removes the fleet arm of `runClassRefusal` that Plan 3 kept (Plan 3 D4). Until Task 16 merges, runs stay refused on fleet boxes; sessions are admitted there from Task 10 on, because their transport never needed a box write.

## Where the code differs from the spec (for the index's list)

1. **Console to box is not "over the box's existing outbound tunnel" (spec §5.10, Transport).** The code cannot carry that:
   - The tunnel hub lives in the agent's edge process on the console's box (`internal/edge/tunnel.go:81-98`). The console process has no door to it.
   - The box end of a tunnel serves the box's edge, which routes by Host to tenant sockets (`internal/host/agent.go:927`, `internal/tunnelclient/tunnelclient.go:271-293`), not to the agent.
   - Platform boxes have no tunnel at all (`tunnelLoop` is inert without `CARLOS_TUNNEL_*`, `internal/host/tunnel_client.go:35-46`). A single-tenant deployment's boxes (spec §6 step 4) could then never host a session.

   This plan keeps the property the spec wanted: nothing connects to a box. Every box dials out to the console's box door for each session. The door's address comes from a grant the console signs with the release key (`s.cfg.Key`, `internal/console/server.go:575`, the key door-key records are signed with at `internal/console/apidoorkeys.go:142`). The box verifies the grant with `CARLOS_RELEASE_PUBKEY`, which every box already holds (`internal/hostenv/hostenv.go:45`). A fleet box also presents its tunnel credential on the dial. No new box setting is needed.
2. **`carlos run`'s box-side record writes are not available on fleet boxes.** The store door lets a fleet box write only `fleets/<fleet>/**` and its app log families (`internal/edge/storedoor.go:530-566`). Sessions therefore make the box write nothing to the bucket. Every state change is the console's, and box results travel on the session's own connection.
3. **The run design's "the console never connects to a box" still holds.** What is new is that boxes connect to the console. The db region forward spec rejected the edge mesh for console-to-box traffic (`2026-10-22-db-region-forward-design.md` §5.1), and this plan does not use it either.

## Global Constraints

- C9 (verbatim): "An interactive session runs inside the instance's namespace and slice like every other process of the instance (C5), and is refused unless the app allows it." Each half has a test that fails if it breaks (Tasks 4, 5, 8, 12, 15).
- C5 (verbatim): "Every rootfs process (web, workers, seed, run) is inside the instance's slice and tier. Nothing the image starts escapes the cgroup."
- Authority (spec §5.10): "Members with a role that may run commands today, plus an explicit per-app setting that allows interactive sessions, off by default." Today that means a person who is a member (run spec §2 ruling 1). Service credentials are refused (`svcrole.Set{}`).
- Audit (spec §5.10): "Who, which instance, start, end and exit status, as `carlos run` records today. Keystrokes and output are not recorded in v1."
- Limits: at most one session per instance at a time, beside any run. A session ends after 30 minutes with no keystroke, and after 6 hours at most (`runs.MaxTimeout`). Pickup window 60 s (`runs.PickupWindow`). Hangup grace 10 s. Keepalive every 15 s; a connection is lost after 45 s of silence.
- Hibernated instances are woken first, through `Service.RunCmd`'s wake (`internal/activator/cmd.go:449-484`), as `carlos run` does.
- Host lifecycle claim: a box with claim control armed refuses (`refused: "claim"`, from `ErrCmdClaim`, `internal/activator/cmd.go:31`, and the control service's `claimAwareLegacy` 503, `internal/instancectl/server.go:1066-1074`). A host-claim console refuses every session route with RFS-6-C35, listed in `claimUnsupported`.
- R6: the platform never inspects an image. `carlos console` resolves only the manifest's declared `console` process (`release.ProcessConsole`, Plan 1).
- No new Go module. Use `golang.org/x/net/websocket` and `golang.org/x/sys/unix`, both already required.
- Linux-only syscalls (pty ioctls, `SCM_RIGHTS`, `TIOCSCTTY`) go behind `//go:build linux` with a `!linux` stub. The CLI's terminal code builds on darwin, linux and windows. Windows refuses with RFS-6-C07.
- Copy: every user-facing string is in the table at the end, IDs `RFS-6-C01` to `RFS-6-C64`. The series deck gates them (Plan 1 Task 1). Style: no em dashes, lower case after a full stop inside a sentence (the run deck's voice), neutral names only (`shop`, `example.com`).
- Census, per the index's repo rules:
  - new routes join `internal/console/testdata/claim-routes.txt` with claim fixtures;
  - new person-only doors join `closedDoors` (`internal/console/svcroutes_test.go:85`);
  - the setting door joins `policyDoors` (`:81`);
  - changes to root-run code (the control service) re-pin `TestPlan14RootReadCensus` through the census overlay recipe, with a proposal on amadan #280 for Paul's ruling.

  No console SQL table is added. The `sessions` table name is taken, by web logins.
- Test names: `shop`, hosts under `example.com`. A claim or console fixture that seeds a tenant-named app is given a `shop` app of its own (a `shopManifest()` helper: `titoManifest()` with the name changed, as Plan 4 adds one; reuse Plan 4's if it has merged), never the tenant's name.
- Tests: locally, only the touched package with `-run`, and leave `GOCACHE` at its default. New `internal/host` tests call `t.Parallel()` unless they set env, cwd, umask, log output or package vars.
- Refusals and launches are tested through real wiring: a real `console.Server` on `httptest`, a real activator with the existing fake control channel, and, in Task 15, real units on the root runner.

## Review Focus

1. **The member's terminal is left in raw mode.** This can happen on any exit path after raw mode starts: an End frame, a console refusal after the upgrade, a WebSocket read error, SIGTERM or SIGHUP to the CLI, or a panic in the bridge. Expected: the terminal is restored every time before the last line is printed. Test: Task 13 `TestSessionRestoresTheTerminalOnEveryExit`.
2. **A console restart or release while sessions are open.** Every open session ends. The CLI says it lost the console (RFS-6-C17). Each box closes its session within its bound. The next session on the same instance must not be refused as "already open" because of the dead process's record marker. Test: Task 10 `TestAdmissionReplacesAMarkerFromAnotherConsoleBoot` and Task 11 `TestSweepClearsMarkersOfOtherBoots`.
3. **A flood of output or a large paste.** Expected: nothing buffers without bound. A slow reader slows the tenant through the pty, because every hop sends synchronously, one frame at a time. Test: Task 11 `TestSpliceAppliesBackpressure`.
4. **The box never dials.** Causes: a box on a release before this plan, a fleet box whose firewall lets only the tunnel host through, a box with no `CARLOS_RELEASE_PUBKEY`. Expected: at 60 s the CLI says no box opened the session, names the likely causes (RFS-6-C18) and exits 3. The marker is cleared, so a retry is admitted. Test: Task 10 `TestPickupWindowExpiresTheSession`.
5. **Two members open a session on one instance at the same moment, or a move starts as a session opens.** Expected: exactly one is admitted, by the record's ETag, and the other gets RFS-6-C32. A move freeze interrupts an open session with the move's stop reason. Test: Task 10 `TestTwoSessionsRaceOneAdmission` and `TestAdmissionHoldsItsReservationUntilRegistered` (the gap between the record and the hub, Astra R1 finding 10), and Task 9 `TestEveryStopPathSettlesTheSessionBeforeReplicationCloses`.

---

## File structure

| Path | Responsibility |
|---|---|
| `internal/interactive/` (new) | ids, bucket keys, limits, the frame protocol over x/net/websocket, `Open`/`Status`/`End`, the signed `Grant` |
| `internal/provision/interactive.go` (new) | `InteractiveState` on the record; admit and clear transitions |
| `internal/provision/reconcile.go` | the `InteractiveSeen` hook beside `RunSeen` |
| `internal/appconfig/interactive.go` (new) | the per-app `Interactive` setting in the default bundle |
| `internal/console/apiinteractivesetting.go` (new) | `PUT …/interactive`, the setting door |
| `internal/console/apiinteractive.go` (new) | the CLI's WebSocket door: refusals, admission, grant, audit |
| `internal/console/interactivehub.go` (new) | in-process sessions, the box attach, the splice, the end |
| `internal/console/apiinteractivebox.go` (new) | `GET /api/box/interactive/{id}`, the box door |
| `internal/console/runsweep.go` | an interactive phase in the existing sweep worker |
| `internal/host/units/carlos-instance-tty@.service`, `carlos-instance-rootfs-tty@.service` (new) | the session units |
| `internal/host/units/*.service` (instance templates, probe) | `TemporaryFileSystem=/dev/pts:ro` in the namespace block |
| `internal/instancectl/names.go`, `cmd.go`, `server.go`, `stagedexe.go`, `client.go` | `RoleTTY`, `POST /tty`, `GET /tty/{host}`, stop, reset and sweep coverage |
| `internal/instanceexec/tty_linux.go`, `tty_other.go` (new), `exec.go`, `probe.go` | the trampoline's tty role; the `pts-private` probe check |
| `internal/activator/pty_linux.go`, `pty_other.go` (new), `cmdunit.go`, `cmd.go`, `activator.go`, `prepare.go` | pty allocation and handoff; the tty start; the entry's `tty` hold |
| `internal/layout/plan.go` | `launch.tty.json` is a platform name |
| `internal/host/interactive.go` (new), `agent.go`, `changeindex.go` | the box's session worker and its wiring |
| `interactive_cli.go`, `interactive_term_unix.go`, `interactive_term_linux.go`, `interactive_term_darwin.go`, `interactive_term_other.go` (new), `run.go`, `apps_swap.go`, `main.go` | `carlos run -it`, `carlos console`, `carlos apps set --interactive` |
| `internal/host/runrelay.go` (new), `runexec.go`, `runs.go`; `internal/console/apirunsbox.go` (new), `apiruns.go` | Task 16: `carlos run` on fleet boxes over the box door (R7) |
| `docs/site/cli.md` | the sections |

---

### Task 1: Preflight and copy rows

No code. This task proves the dependencies are on `main` and the copy is approved.

**Files:**
- Modify: `docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md` (only if its RFS-6 rows are missing)

**Interfaces:**
- Consumes: Plan 1's gate (the series deck and its built list); Plan 2's `carlos-instance-rootfs-cmd@.service`, its `/cmd` rootfs branch and `ptsPrivate`; Plan 3's `Record.Runtime`; Plan 2's `Route.Runtime`; `runClassRefusal` as Plan 3 leaves it (fleet arm kept, D4 of Plan 3).
- Produces: nothing new.

- [ ] **Step 1: Check the dependencies are merged**

Run:
```bash
git grep -n 'carlos-instance-rootfs-cmd@' -- internal/host/units internal/instancectl | head -3
git grep -n 'Runtime  *string' -- internal/provision/provision.go internal/registry | head -3
git grep -n 'ProcessConsole' -- internal/release | head -2
```
Expected: each prints at least one line. If any prints nothing, stop: Plans 1 to 3 are not merged.

- [ ] **Step 2: Check that `carlos run` admits a rootfs row**

Read `runClassRefusal` (`internal/console/apiruns.go:55-70` at 64a002c8) as Plan 3 left it. Expected: it returns `""` for a `Runtime == "rootfs-v1"` record that does not sleep on a platform box (Plan 3 Task 12), and still refuses every fleet-placed record (`:66-68`, Plan 3 D4: kept until this plan's Task 16, ruling R7). If the always-on refusal (`:61`) still applies to rootfs records, stop and raise it. Sessions do not use the fleet arm: Task 10 splits `runClassRefusal` into `instanceClassRefusal` (every arm but the fleet one, which sessions use) and the fleet arm on top (which runs keep until Task 16).

- [ ] **Step 3: Check the copy rows**

Confirm that rows RFS-6-C01 to RFS-6-C64 (the table at the end of this plan) are in the deck and marked approved. If they are missing, add them as pending, exactly as written here, and stop until Paul has reviewed them. (Note: the deck was approved by delegation on 2026-10-24 (Paul asked for a Luna copy pass instead of a string-by-string review; see the deck header), so the gate's approval step is satisfied; the step applies only to rows added after that date.) Every later task adds the ids it writes to the series gate's built list (Plan 1 Task 1's test) in the same commit.

---

### Task 2: `internal/interactive`, the shared vocabulary

**Files:**
- Create: `internal/interactive/interactive.go` (ids, keys, limits, `Open`, `Status`, `End`)
- Create: `internal/interactive/frames.go` (the WebSocket frame protocol)
- Create: `internal/interactive/grant.go` (the signed grant, the box token)
- Test: `internal/interactive/interactive_test.go`, `frames_test.go`, `grant_test.go`

**Interfaces:**
- Consumes: `runs.CheckArgv`, `runs.PickupWindow`, `runs.MaxTimeout`, `runs.RefusedFlat|Claim|Wake|Incarnation|Import` (`internal/runs/runs.go:21-52`); `release.AppPrefix`; `release.ProcessConsole` (Plan 1).
- Produces:
```go
package interactive

const (
    Subprotocol    = "carlos-interactive/1"
    MaxFrame       = 64 << 10
    RunChunkHeader = 12                                // seq uint64 big-endian, stream byte, 3 reserved zero bytes
    RunMaxFrame    = 1 + RunChunkHeader + runs.ChunkBytes // 262,157: the kind byte, the header and one full output chunk; the run relay only (Task 16)
    KeepaliveEvery = 15 * time.Second
    KeepaliveLost  = 45 * time.Second
    PickupWindow   = runs.PickupWindow // 60 s
    IdleTimeout    = 30 * time.Minute
    MaxDuration    = runs.MaxTimeout   // 6 h
    HangupGrace    = 10 * time.Second
    OpenWait       = 10 * time.Second
    DefaultTerm    = "xterm-256color"
    DefaultCols, DefaultRows = 80, 24
    MaxCols, MaxRows         = 1000, 1000
    HeaderToken      = "X-Carlos-Session-Token"
    AttachPathPrefix = "/api/box/interactive/"
)
func NewID(r io.Reader) (string, error) // "tty_" + 26 of [a-z2-7], 128 bits, runs' encoding
func MintID() (string, error)
func ValidID(id string) bool           // ^tty_[a-z2-7]{26}$
func Prefix(acct, app string) string   // release.AppPrefix(acct, app) + "interactive/"
func GrantKey(acct, app, id string) string // Prefix + id + ".json"
func AttachURL(origin, id string) string   // origin + AttachPathPrefix + id
func WebSocketURL(httpURL string) (string, error) // https->wss, http->ws, other schemes refused

type Open struct {
    Schema  int      `json:"schema"`  // 1
    Argv    []string `json:"argv,omitempty"`
    Process string   `json:"process,omitempty"` // "" or release.ProcessConsole
    Term    string   `json:"term"`
    Cols    int      `json:"cols"`
    Rows    int      `json:"rows"`
}
func (o Open) Normalized() Open // Term "" -> DefaultTerm; Cols or Rows 0 -> 80x24
func (o Open) Check() error     // ErrBadSchema, ErrNoCommand, ErrProcessWithArgv, ErrBadProcess, ErrBadTerm, ErrBadSize, or runs.CheckArgv's error

type Status struct{ State string `json:"state"` }
const (StateWaiting = "waiting"; StateStarting = "starting"; StateStarted = "started")

type End struct {
    Reason  string    `json:"reason"`
    Exit    int       `json:"exit"`
    Refused string    `json:"refused,omitempty"`
    Detail  string    `json:"detail,omitempty"` // a console sentence, a wake reason, a stop reason
    Started time.Time `json:"started,omitempty"`
    Ended   time.Time `json:"ended"`
    Box     string    `json:"box,omitempty"`
}
const (
    EndExited = "exited"; EndIdle = "idle"; EndLimit = "limit"; EndHangup = "hangup"
    EndInterrupted = "interrupted"; EndLost = "lost"; EndExpired = "expired"
    EndCancelled = "cancelled"; EndReplaced = "replaced"; EndRefused = "refused"
)
const (RefusedOff = "off"; RefusedBusy = "busy") // beside runs.Refused*

const (KindData byte = 'd'; KindResize byte = 'r'; KindAlive byte = 'k'
       KindOpen byte = 'o'; KindStatus byte = 's'; KindEnd byte = 'x')
func Send(ws *websocket.Conn, kind byte, payload []byte) error // SendFrame(ws, kind, payload, MaxFrame)
func SendFrame(ws *websocket.Conn, kind byte, payload []byte, maxFrame int) error // one binary message, kind byte first; refuses 1+len(payload) > maxFrame with ErrFrameTooBig
func SendJSON(ws *websocket.Conn, kind byte, v any) error
func Receive(ws *websocket.Conn) (kind byte, payload []byte, err error) // ErrBadFrame on an empty or text message
func ResizePayload(cols, rows uint16) []byte // 4 bytes, big-endian
func ParseResize(p []byte) (cols, rows uint16, ok bool) // ok only for 4 bytes, both in 1..1000
func NewServer(h func(*websocket.Conn)) websocket.Server // Handshake accepts only Subprotocol; it does not check Origin, because every route behind it authenticates by header
func Dial(ctx context.Context, url, origin string, header http.Header) (*websocket.Conn, error) // DialFrame(ctx, url, origin, header, MaxFrame)
func DialFrame(ctx context.Context, url, origin string, header http.Header, maxFrame int) (*websocket.Conn, error) // TLS NextProtos {"http/1.1"}, Protocol {Subprotocol}, MaxPayloadBytes maxFrame

type Grant struct {
    V           int       `json:"v"` // 1
    ID          string    `json:"id"`
    Account     string    `json:"account"`
    App         string    `json:"app"`
    Host        string    `json:"host"`
    Incarnation string    `json:"incarnation"`
    Attach      string    `json:"attach"` // AttachURL(console origin, ID)
    Token       string    `json:"token"`  // the box's bearer for the attach
    By          string    `json:"by"`
    IssuedAt    time.Time `json:"issued_at"`
    PickupBy    time.Time `json:"pickup_by"`
}
func SignGrant(priv ed25519.PrivateKey, g Grant) ([]byte, error)
func VerifyGrant(pub ed25519.PublicKey, wire []byte, now time.Time) (Grant, error) // ErrGrantSignature, ErrGrantShape, ErrGrantExpired
func MintToken() (plain string, hash [32]byte, err error) // 32 random bytes, base64url
func TokenMatches(plain string, hash [32]byte) bool       // constant time
```
The grant's wire form is the doorkey shape, `{"payload": base64(json), "sig": base64}` (`internal/doorkey/doorkey.go:155-185`). The signature covers `"carlos-interactive-grant/1\n" + payload`, so no doorkey or channel-pointer signature can stand in for a grant. `VerifyGrant` refuses an id that fails `ValidID`, a host that fails `provision.ValidHostShape`, an `Attach` that is not http(s) or does not end in `AttachPathPrefix+ID`, an `IssuedAt` more than 2 minutes in the future, and `now` past `PickupBy`.

- [ ] **Step 1: Write the failing tests**

```go
func TestIDShape(t *testing.T) // NewID(bytes.NewReader(make([]byte,16))) == "tty_aaaaaaaaaaaaaaaaaaaaaaaaaa"; ValidID rejects "run_…", "tty_", "tty_../x", 25 or 27 letters
func TestOpenCheck(t *testing.T) // table:
//  {Argv: nil, Process: ""} -> ErrNoCommand
//  {Argv: {"sh"}, Process: "console"} -> ErrProcessWithArgv
//  {Process: "web"} -> ErrBadProcess
//  {Argv: {"bin/rails","console"}, Term: "xterm-256color", Cols: 120, Rows: 40} -> nil
//  Term "x;rm" -> ErrBadTerm; Term of 65 bytes -> ErrBadTerm
//  Cols 0 after Normalized() -> 80; Cols 1001 -> ErrBadSize
//  Argv with "\x00" -> errors.Is(err, runs.ErrArgNUL)
func TestResizeRoundTrip(t *testing.T) // ParseResize(ResizePayload(120,40)) == 120,40,true; 3 bytes, 0x0 and 1001 -> ok false
func TestFramesRoundTripAndRefuseOversize(t *testing.T) // httptest server from NewServer echoing; Send/Receive each kind; Send of MaxFrame bytes -> ErrFrameTooBig; a text message -> ErrBadFrame; a receiver at MaxFrame given a larger frame -> websocket.ErrFrameTooLarge
func TestRunFramesCarryAFullChunk(t *testing.T) // finding 11: both ends at RunMaxFrame (DialFrame, and the server sets ws.MaxPayloadBytes): SendFrame of KindData with RunChunkHeader + runs.ChunkBytes (262,156) bytes round-trips byte for byte; one byte more -> ErrFrameTooBig; the same full frame to a MaxFrame receiver -> websocket.ErrFrameTooLarge
func TestDialRefusesAnotherSubprotocol(t *testing.T) // a server whose Handshake wants "x" -> Dial fails
func TestGrantVerifies(t *testing.T)
func TestGrantRefusesTamperWrongKeyAndExpiry(t *testing.T) // flip any payload byte -> ErrGrantSignature; other key -> ErrGrantSignature; now > PickupBy -> ErrGrantExpired; Attach "https://evil.example.com/x" -> ErrGrantShape
func TestADoorKeySignatureIsNotAGrant(t *testing.T) // doorkey.Sign(priv, rec) bytes -> VerifyGrant error
func TestTokenMatches(t *testing.T)
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/interactive/ -run 'TestIDShape|TestOpenCheck|TestResize|TestFrames|TestRunFrames|TestDial|TestGrant|TestADoorKey|TestToken' -count=1`
Expected: FAIL, because the package does not exist yet.

- [ ] **Step 3: Implement the three files to the interfaces above**

`SendFrame` writes `kind` then payload as one `websocket.Message` binary send. `Receive` uses `websocket.Message.Receive` into `[]byte`; a `string` (text frame) is `ErrBadFrame`. Term pattern: `^[A-Za-z0-9][A-Za-z0-9.+_-]{0,63}$`.

- [ ] **Step 4: Run them and see them pass**

Run the same command. Expected: PASS. Then `GOOS=windows go build ./internal/interactive/ && GOOS=darwin go build ./internal/interactive/`. Expected: no output.

- [ ] **Step 5: Commit**

```bash
git add internal/interactive
git commit -m "interactive: ids, limits, frames and the signed grant (rootfs plan 6)"
```

---

### Task 3: The record marker and reconcile's hook

**Files:**
- Create: `internal/provision/interactive.go`
- Modify: `internal/provision/provision.go:70-76` (the field beside `ActiveRun`)
- Modify: `internal/provision/reconcile.go:129-135` (the field) and `:1177-1179` (the call)
- Test: `internal/provision/interactive_test.go`

**Interfaces:**
- Consumes: `updateRecord` (the transition helper `SetRecordRun` wraps, `internal/provision/run.go:80-83`); `ErrRunMoving`, `ErrRunImport` (`run.go:52-62`).
- Produces:
```go
type InteractiveState struct {
    ID       string    `json:"id"`
    By       string    `json:"by,omitempty"`
    Console  string    `json:"console"`   // the admitting console process's boot id
    PickupBy time.Time `json:"pickup_by"`
}
// Record gains, beside ActiveRun:
Interactive *InteractiveState `json:"interactive,omitempty"`

type InteractiveAdmission struct {
    ID, By, Console string
    PickupBy        time.Time
    // Live reports whether an existing marker is a session this console still holds.
    // nil means every existing marker is live.
    Live func(InteractiveState) bool
}
var (ErrInteractiveOpen = errors.New("provision: an interactive session is open on the instance")
     ErrInteractiveConflict = errors.New("provision: interactive session state conflict"))
type InteractiveOpenError struct{ State InteractiveState } // Is(ErrInteractiveOpen)
func SetRecordInteractive(ctx context.Context, s release.Store, acct, app, host string, mut func(*Record) error) (*Record, error)
func InteractiveAdmit(p InteractiveAdmission) func(*Record) error // order: malformed -> ErrInteractiveConflict; Move != nil -> ErrRunMoving; live marker -> *InteractiveOpenError; ImportUncommitted -> ErrRunImport; else set (replacing a dead marker)
func InteractiveClear(id string) func(*Record) error // ErrInteractiveConflict unless the marker names id
// ReconcileConfig gains:
InteractiveSeen func(rec Record) // called like RunSeen when rec.Interactive != nil
```
Sessions do not refuse moves, and the move transitions are not touched. A move in flight refuses a new session, and a move freeze interrupts an open one on the box (Task 9).

- [ ] **Step 1: Write the failing tests**

```go
func TestInteractiveAdmitAndClear(t *testing.T) // admit -> record JSON has "interactive":{"id":"tty_a",...}; Clear("tty_b") -> ErrInteractiveConflict; Clear("tty_a") -> field absent
func TestInteractiveAdmitRefusesALiveMarkerAndReplacesADeadOne(t *testing.T) // Live returns true -> *InteractiveOpenError naming By; Live returns false -> replaced, new ID stored
func TestInteractiveAdmitRefusesMovesAndImports(t *testing.T) // rec.Move set -> errors.Is(ErrRunMoving); uncommitted import -> ErrRunImport
func TestInteractiveDoesNotBlockAnOpenRunOrAMove(t *testing.T) // ActiveRun queued -> admit succeeds; marker present -> SetRecordMove succeeds
func TestOrdinaryWritersCarryInteractive(t *testing.T) // TestOrdinaryWritersCarryActiveRun's shape (run_test.go:188): SetRecordRegion and UpdateRecord leave m["interactive"] byte-identical
func TestReconcileCallsInteractiveSeen(t *testing.T) // a pass over a record with a marker calls the hook once; a record without one does not
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/provision/ -run 'TestInteractive|TestOrdinaryWritersCarryInteractive|TestReconcileCallsInteractiveSeen' -count=1`
Expected: FAIL, undefined: InteractiveState.

- [ ] **Step 3: Implement the transitions and the hook as specified**

The hook call goes in the same loop as `RunSeen` (`reconcile.go:1177`), guarded by `cfg.InteractiveSeen != nil && rec.Interactive != nil`.

- [ ] **Step 4: Run them and see them pass, then the record's census**

Run the Step 2 command, then `go test ./internal/provision/ -run 'TestPlan14RootReadCensus|TestOrdinaryWriters' -count=1`. Expected: PASS. If the root-read census moved, follow the census overlay recipe and post the proposal on #280 before going on.

- [ ] **Step 5: Commit**

```bash
git add internal/provision
git commit -m "provision: the interactive session marker and reconcile's hook (rootfs plan 6)"
```

---

### Task 4: The per-app setting (`carlos apps set --interactive on|off`)

**Files:**
- Create: `internal/appconfig/interactive.go`; Modify: `internal/appconfig/appconfig.go:87-88` (the field beside `Swap`)
- Create: `internal/console/apiinteractivesetting.go`; Modify: `internal/console/authcli.go:914` (register beside `/swap`)
- Modify: `apps_swap.go:20-47` (usage, strings), `:94-170` (flag, request, `appsSetRun`)
- Modify: `internal/console/svcroutes_test.go:81` (`policyDoors`) and `:85-235` (`closedDoors`); `internal/console/testdata/claim-routes.txt`; `internal/console/claim_invariant_fixtures_test.go` (a door fixture beside `:1898`)
- Test: `internal/appconfig/interactive_test.go`, `internal/console/apiinteractivesetting_test.go`, `apps_swap_test.go`

**Interfaces:**
- Consumes: `release.WithAppMutation`, `getForWriteAt`, `touchLogged` (`internal/appconfig/swap.go:58-115`); `apiAccountApp`, `allowWrite`, `readJSONStrictLimit`, `configStoreError`, `audit`, `bumpSerial` (as `handleAPISwapPut` uses them, `internal/console/apiswap.go:32-85`); `RoleOwner`.
- Produces:
```go
// appconfig.Manifest gains (default bundle only, additive to schema 1, omitempty):
Interactive bool `json:"interactive,omitempty"`
func GetInteractive(ctx context.Context, s release.Store, acct, app string) (bool, error) // no config.json -> false
func SetInteractive(ctx context.Context, s release.Store, acct, app string, on bool) (bool, error) // writes nothing when unchanged; off is the absent key
// console: PUT /api/cli/apps/{account}/{app}/interactive, cliRoute with svcrole.Set{}
// body {"interactive": true|false} (strict reader, 8 KiB); answer {"interactive": bool}
// turning it on needs acct.Role == RoleOwner (403 RFS-6-C38); any member may turn it off
// CLI: (s *apiSession) setInteractive(ctx, a apiAcct, app string, on bool) (bool, error)
// appsSetRun(ctx, sess, acct, app, swapReq, policy, interactive *bool)
```

- [ ] **Step 1: Write the failing tests**

```go
// appconfig
func TestInteractiveDefaultsOffAndWritesNothing(t *testing.T) // GetInteractive on no config.json -> false; SetInteractive(false) -> no object created
func TestInteractiveOnKeepsTheRestOfTheBundle(t *testing.T) // vars, Swap and ExecDelivery survive; JSON has "interactive": true
func TestSettingInteractiveRestartsNothing(t *testing.T) // render a route's exec config before and after SetInteractive(true): bytes equal (renderExecConfig, syncexec.go:1421), so config sync writes nothing
// console
func TestInteractiveSettingNeedsAnOwnerToTurnOn(t *testing.T) // member -> 403 RFS-6-C38 and config unchanged; owner -> 200 {"interactive":true}, audit row RFS-6-C40, serial bumped
func TestInteractiveSettingAnyMemberTurnsOff(t *testing.T)
func TestInteractiveSettingRefusesServiceCredentials(t *testing.T) // 403 closed-door sentence
func TestInteractiveSettingRefusesAMissingField(t *testing.T) // {} -> 400 RFS-6-C39
// CLI
func TestAppsSetInteractive(t *testing.T) // "on" and "off" build the request; "yes" -> RFS-6-C43; nothing given -> RFS-6-C47; output RFS-6-C44 / C45
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/appconfig/ -run 'TestInteractive|TestSettingInteractive' -count=1; go test ./internal/console/ -run TestInteractiveSetting -count=1; go test . -run TestAppsSetInteractive -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement**

`SetInteractive` copies `claimRawSetSwapPolicy`'s CAS read-modify-write, inside `release.WithAppMutation(…, "appconfig.SetInteractive", …)`. The CLI flag is `--interactive`, a string `on|off`, given alongside `--swap`. Replace `appsSetNothing` with RFS-6-C47 (one definition, `apps_swap.go:39`, used at `:98`, `:161` and `apps_updates.go:93`). Count the occurrences at the base commit before the edit.

- [ ] **Step 4: Census, then run everything**

- Add `"/{app}/interactive"` to `policyDoors`.
- Add `"PUT /api/cli/apps/{account}/{app}/interactive"` to `closedDoors`.
- Add `route PUT /api/cli/apps/{account}/{app}/interactive` to `claim-routes.txt`.
- Add a door fixture: `claimAPI(http.MethodPut, "/api/cli/apps/bab/shop/interactive", `{"interactive":true}`)`, the swap fixture's shape.

Run: the Step 2 commands, then `go test ./internal/console/ -run 'TestEveryCLIDoorNamesItsRoles|TestClaimConsoleRouteCensus|TestClaimConsoleMutationInvariant' -count=1`. Expected: PASS.

- [ ] **Step 5: Commit** (add RFS-6-C38 to C47 to the built list)

```bash
git add internal/appconfig internal/console apps_swap.go apps_swap_test.go
git commit -m "interactive: the per-app setting and carlos apps set --interactive (rootfs plan 6)"
```

---

### Task 5: The tty role's names, the templates, `/dev/pts` hidden, the probe check

**Files:**
- Modify: `internal/instancectl/names.go:25-44` (role), `:71-99` (prefixes, sources)
- Create: `internal/host/units/carlos-instance-tty@.service`, `internal/host/units/carlos-instance-rootfs-tty@.service`
- Modify: the namespace block of every binary instance template and the binary probe (`carlos-instance@`, `-gen@`, `-seed@`, `-sidecar@`, `-cmd@`, `-probe`). Add after `TemporaryFileSystem=/dev/mqueue:ro` (`carlos-instance-cmd@.service:103`): `TemporaryFileSystem=/dev/pts:ro`, with a comment saying why. Plan 2's rootfs block already carries the line (deviation 2); it is not edited.
- Modify: `internal/instanceexec/probe.go` (`runChecks` calls Plan 2's `ptsPrivate(e)` as the `pts-private` line; `probeEnv.devPts` and `openPtmx` are Plan 2's)
- Modify: `internal/host/units_rootfs_test.go` (Plan 2's `rootfsTemplates` gains `carlos-instance-rootfs-tty@.service`; its per-unit table gains the tty lines; the `added` entry for `/dev/pts:ro` in `TestRootfsNamespaceRestatesTheBinaryBlock` is dropped, since the binary block now has it)
- Modify: `internal/layout/plan.go:208` (the role list)
- Test: `internal/host/units_isolation_test.go:231-317, 421-479`, `internal/host/host_test.go:45`, `internal/host/units_hardening_test.go:45,113`, `internal/instancectl/names_test.go`, `internal/instanceexec/probe_test.go`

**Interfaces:**
- Consumes: Plan 2's `carlos-instance-rootfs-cmd@.service`, its rootfs block, `RootfsUnitName`, `IsRootfsUnit`, `RootfsExeDir`, `ptsPrivate`.
- Produces:
```go
const RoleTTY Role = "tty"          // ParseRole accepts it
const UnitPrefixTTY = "carlos-instance-tty@"
const UnitPrefixRootfsTTY = "carlos-instance-rootfs-tty@"
const (TTYExeApp = "tty-app"; TTYExeLive = "tty-live")
const TTYHello = "carlos-tty/1" // the one payload sent with the pty fd
func OneShot(r Role) bool       // RoleCmd or RoleTTY
// UnitName(RoleTTY, host) == "carlos-instance-tty@" + Escape(InstanceID(host)) + ".service"
// RootfsUnitName(RoleTTY, host) == "carlos-instance-rootfs-tty@" + Escape(InstanceID(host)) + ".service" (Plan 2's function learns the role)
// IsRootfsUnit and ParseUnitName learn UnitPrefixRootfsTTY ((RoleTTY, esc)); RootfsExeDir(root, key, RoleTTY) is <root>/<key>/rootfs/tty
```
The tty template is `carlos-instance-cmd@.service` with exactly these swaps, and `TestTTYTemplateEqualsCmdOutsideTheNamedLines` holds them:

| cmd line | tty line |
|---|---|
| `Description=carlos exec-backed instance %I (cmd)` | `Description=carlos exec-backed instance %I (tty)` |
| `ExecStart=/opt/carlos/carlos instance-exec cmd %I` | `ExecStart=/opt/carlos/carlos instance-exec tty %I` |
| `ExecStopPost=/opt/carlos/carlos instance-exit cmd %I` | `ExecStopPost=/opt/carlos/carlos instance-exit tty %I` |
| `StandardOutput=file:/run/carlos/logs/%I.cmd.sock` | `StandardInput=file:/run/carlos/logs/%I.tty.sock` then `StandardOutput=journal` |
| `StandardError=file:/run/carlos/logs/%I.cmd-err.sock` | `StandardError=journal` |
| `BindReadOnlyPaths=/run/carlos-control/exe/%I/cmd-app:/opt/carlos/app /run/carlos-control/exe/%I/cmd-live:/opt/carlos/live` | the same with `tty-app` and `tty-live` |

PID 1 connects `StandardInput=file:` to the agent's socket as root, outside the namespace, on the nosymfollow logs mount, as for the cmd streams. The journal lines carry only the trampoline's own diagnostics, because the tenant's stdio is the pty. The rootfs tty template is Plan 2's `carlos-instance-rootfs-cmd@.service` with the same `Description=`, `ExecStart=` (`instance-exec --rootfs tty %I`), `ExecStopPost=` (`instance-exit tty %I`) and stdio swaps, and with every `rootfs/cmd/` path under `/run/carlos-control/exe/%I/` (its `RootImage=` and its two `BindReadOnlyPaths=` sources) as `rootfs/tty/`. It binds no `tty-app`/`tty-live` (the image is the app), and its namespace block is Plan 2's rootfs block, byte for byte.

- [ ] **Step 1: Write the failing tests**

```go
func TestTTYTemplateEqualsCmdOutsideTheNamedLines(t *testing.T) // TestCmdTemplateEqualsSeedOutsideTheNamedLines's method (units_isolation_test.go:421) with the table above
func TestRootfsTTYTemplateEqualsRootfsCmdOutsideTheNamedLines(t *testing.T) // the swaps above, and rootfs/cmd/ -> rootfs/tty/; Plan 2's TestRootfsTemplatesShareOneNamespace and TestRootfsTemplatesBindOnlyTheInstancesOwnAndRoots then cover it through rootfsTemplates
// TestInstanceTemplatesShareOneNamespace: add both tty templates to its list (:242), and "TemporaryFileSystem=/dev/pts:ro" to its wants (:247)
// TestInstanceTemplatesShareOneNamespace's per-unit wants: "carlos-instance-tty@.service": {"Type=oneshot","RemainAfterExit=yes","TimeoutStartSec=6h5m",
//   "ExecStart=/opt/carlos/carlos instance-exec tty %I","StandardInput=file:/run/carlos/logs/%I.tty.sock","Slice=carlos-instances-%i.slice",
//   "KillMode=mixed","TimeoutStopSec=20","WorkingDirectory=/data/instances/%I","User=carlos"}; no SuccessExitStatus=
func TestRoleTTYNames(t *testing.T) // ParseRole("tty"); UnitName(RoleTTY,"bill-2.example.com") == `carlos-instance-tty@bill\x2d2.example.com.service`; ParseUnitName round trip; OneShot
func TestProbePtsPrivate(t *testing.T) // fixture: devPts empty and ptmx open fails -> "pts-private" ok; devPts lists "0" -> fail; ptmx opens -> fail (and Ready false)
```
Also add both tty templates to the embedded-unit list in `host_test.go:45` and to the hardening lists (`units_hardening_test.go:45`, `:113` with `{"%I", "tty-"}`), and add `RoleTTY` to `layout/plan.go:208`'s platform-name list.

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/host/ -run 'TestTTYTemplate|TestRootfsTTYTemplate|TestInstanceTemplatesShareOneNamespace|TestEmbeddedUnits|TestUnitsHardening' -count=1; go test ./internal/instancectl/ -run TestRoleTTYNames -count=1; go test ./internal/instanceexec/ -run TestProbePtsPrivate -count=1`
Expected: FAIL.

- [ ] **Step 3: Write the names, the two templates, the block line and the probe check**

The binary probe's check is `detail, ok := ptsPrivate(e); pass("pts-private", detail, ok)`: Plan 2 wrote `ptsPrivate` and the production `devPts`/`openPtmx` wiring (and the `!linux` stub) for the rootfs probe, so this task adds one call, not a second implementation.

- [ ] **Step 4: Run them and see them pass**

Run the Step 2 commands. Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/instancectl/names.go internal/instancectl/names_test.go internal/host/units internal/host/*_test.go internal/instanceexec/probe*.go internal/layout/plan.go
git commit -m "units: the tty templates; /dev/pts hidden in every instance namespace (rootfs plan 6)"
```

---

### Task 6: The control service's `/tty` routes

**Files:**
- Modify: `internal/instancectl/cmd.go:41-180` (`handleCmd`, `handleCmdStatus`, `cleanCmdExe` take the role)
- Modify: `internal/instancectl/stagedexe.go:132-150` (`ensureCmdExeAt`, `removeCmdExe` take the role's sources)
- Modify: `internal/instancectl/server.go:323-331` (routes), `:661`, `:695`, `:702` (role sets and the one-shot exe clean), `:726` (sweep patterns), `:788` (sweep exe clean)
- Modify: `internal/instancectl/client.go:197-232`
- Test: `internal/instancectl/cmd_test.go`, `server_test.go`

**Interfaces:**
- Consumes: Task 5's names; Plan 2's rootfs branch in `handleCmd` (`cmd.go:38`): the `runtime=rootfs` request with `image`, `version`, `digest` and `process` or the argv body (D3), `validateStagedImage`, `resolveRootfsLaunch`, `ensureRootfsExe`, `removeRootfsExe`.
- Produces:
```go
// routes, both under claimAwareLegacy:
//   POST /tty           -> s.handleOneShot(RoleTTY)       (POST /cmd -> s.handleOneShot(RoleCmd))
//   GET  /tty/{host}    -> s.handleOneShotStatus(RoleTTY)
func (c *Client) TTY(ctx context.Context, host string, memoryMax int64) (string, error)
func (c *Client) TTYExe(ctx context.Context, host string, memoryMax int64, x StagedExe) (string, error)
func (c *Client) TTYStatus(ctx context.Context, host, invocation string) (CmdStatus, error)
func (c *Client) TTYRootfs(ctx context.Context, host string, memoryMax int64, img StagedImage) (string, error) // POST /tty with Plan 2's rootfs fields (D3)
```
Behaviour is `/cmd`'s exactly, with the role's unit and the role's exe sources; for a rootfs request, the role's rootfs unit (`RootfsUnitName(RoleTTY, host)`) and `RootfsExeDir(..., RoleTTY)`, validated and resolved exactly as Plan 2's `/cmd` rootfs branch does. The tier is set only on a cold slice (`cmd.go:84-89`), so a session is inside the instance's slice and tier (C5, C9). `/stop` and `/reset` accept `RoleTTY`, and `/sweep` lists both tty prefixes and removes `tty-app`/`tty-live`.

- [ ] **Step 1: Write the failing tests**

```go
func TestTTYStartsTheTTYUnitInTheInstanceSlice(t *testing.T) // calls contain "set-property --runtime carlos-instances-h.example.com.slice" (cold) and "start --no-block carlos-instance-tty@h.example.com.service"; never "carlos-instance-cmd@"
func TestTTYLeavesAPopulatedSliceAlone(t *testing.T)
func TestTTYAndCmdRunSideBySide(t *testing.T) // cmd unit active -> POST /tty still starts; tty active -> POST /tty 409
func TestTTYExeUsesItsOwnSources(t *testing.T) // StagedExe lands under exe/<iid>/tty-app and tty-live; cmd-app untouched
func TestRootfsRowStartsTheRootfsTTYUnit(t *testing.T) // runtime=rootfs&image=&version=&digest=&process=console -> "start --no-block carlos-instance-rootfs-tty@…"; launch.json under rootfs/tty/ names the manifest's console argv; an argv body instead -> Process "cmd"; process=web -> 403
func TestTTYStatusLongPoll(t *testing.T) // running / done / gone, as the cmd tests
func TestTTYRefusedWithClaimControlArmed(t *testing.T) // ClaimStop set -> 503 for POST /tty and GET /tty/{host}
func TestSweepCoversTTYUnits(t *testing.T) // list-units pattern includes "carlos-instance-tty@*.service" and the rootfs one; tty exe removed
func TestRootfsTTYStartFollowsTheReleasesJIT(t *testing.T) // R11: a staged manifest with jit: the rootfs tty start carries Plan 2's JIT drop-in and passes Plan 2's effective-property check; without jit, neither; the same assertion Plan 2 makes for /cmd, so the two cannot drift
func TestRootfsTTYNonJITSessionAfterAJITOneReloads(t *testing.T) // Astra R2 finding 1, on Plan 2's loadedJIT model: a jit session's tty start, its end (POST /stop role=tty runtime=rootfs removes the drop-in, no reload), then a non-jit session on the same unit name: "daemon-reload" precedes its "start", and the start answers 200 with MemoryDenyWriteExecute=yes; Plan 2's TestRootfsNonJITStartAfterJITCleanupReloads with role "tty"
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/instancectl/ -run 'TestTTY|TestRootfsRowStartsTheRootfsTTYUnit|TestSweepCoversTTYUnits|TestRootfsTTYStartFollowsTheReleasesJIT|TestRootfsTTYNonJITSessionAfterAJITOneReloads' -count=1`
Expected: FAIL.

- [ ] **Step 3: Parametrize the handlers by role, register the routes, add the client methods**

Replace every `== RoleCmd` that means "a one-shot" with `OneShot(role)`.

- [ ] **Step 4: Run the package's tests and the root-read census**

Run: `go test ./internal/instancectl/ -run 'TTY|Cmd|Sweep|Stop|Reset|Names' -count=1`, then `go test ./internal/provision/ -run TestPlan14RootReadCensus -count=1`. Expected: PASS. The control service is root code, so if the census moves, re-pin it with the overlay recipe and post the proposal on #280. Wait for Paul's ruling before merging.

- [ ] **Step 5: Commit**

```bash
git add internal/instancectl
git commit -m "instance-control: POST /tty and GET /tty/{host} (rootfs plan 6)"
```

---

### Task 7: The trampoline's tty role

**Files:**
- Create: `internal/instanceexec/tty_linux.go`, `internal/instanceexec/tty_other.go`
- Modify: `internal/instanceexec/exec.go:41-67` (usage and dispatch: `tty` reads `launch.tty.json` and launches through `ttyLaunch`)
- Modify: `internal/instanceexec/init_linux.go:64-105` (`runInitChecked` takes the tenant's stdio and whether to give it a controlling terminal)
- Test: `internal/instanceexec/tty_linux_test.go`

**Interfaces:**
- Consumes: `instancectl.RoleTTY`, `instancectl.TTYHello`; `execLaunch`'s validation (`exec.go:80-122`) and Plan 2's `execRootfsLaunch`, unchanged for the tty role: `--rootfs tty %I` runs `execRootfsLaunch(dataDir(), instancectl.RootfsLaunchPath, RoleTTY, inst, ttyLaunch)`, and `launchTarget` learns `RoleTTY` (`launch.tty.json`).
- Produces:
```go
// linux:
func receivePTY(sock *os.File, wait time.Duration) (*os.File, error) // one recvmsg; payload == TTYHello and exactly one SCM_RIGHTS fd, else errNoTerminal; the fd must be a char device with major 136..143 (Unix98 pty slave) answering TCGETS, else errNotAPTY
func ttyLaunch(argv0 string, argv, env []string) error // receivePTY(os.Stdin, 10*time.Second), close fd 0, then runTTYInit
func runTTYInit(argv0 string, argv, env []string, pty *os.File, scope func() error) error
// runTTYInit = runInitChecked with Files {pty,pty,pty} and SysProcAttr{Setsid: true, Setctty: true, Ctty: 0};
// it closes its own copy of pty after the fork, so the agent's master reads EIO once the tenant's side is gone.
// !linux: ttyLaunch returns errors.New("instance-exec: tty sessions need linux")
```
The tenant is a session leader with the pty as its controlling terminal. The trampoline is in another session, so Ctrl-C (0x03) reaches only the tenant's foreground process group through the line discipline. The tenant's process group is orphaned (its parent, the trampoline, is in another session), so the kernel discards a terminal-generated SIGTSTP for it and Ctrl-Z cannot freeze the session. Stop signals (SIGTERM from `KillMode=mixed`) are forwarded as today (`init_linux.go:53`).

- [ ] **Step 1: Write the failing tests** (linux, using real ptys made by the test)

```go
func TestReceivePTYTakesExactlyOnePTY(t *testing.T) // socketpair; send TTYHello + slave fd -> returned fd is a tty
func TestReceivePTYRefusesAPlainFile(t *testing.T) // send a regular file's fd -> errNotAPTY
func TestReceivePTYRefusesNoFdAndWrongHello(t *testing.T) // no SCM_RIGHTS -> errNoTerminal; "hello" payload -> errNoTerminal; nothing within wait -> errNoTerminal
func TestTTYTenantOwnsTheTerminal(t *testing.T) // runTTYInit in a child process (re-exec the test binary): the tenant runs `sh -c 'tty -s && ps -o sid= -o tpgid= -p $$'`;
//   reading the master shows the tenant's sid equals its pid's session and tpgid equals its pgid; writing 0x03 to the master ends a tenant `sleep 30` with exit 130
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/instanceexec/ -run 'TestReceivePTY|TestTTYTenant' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement**

Read with `unix.Recvmsg` into a 64-byte buffer and `unix.CmsgSpace(4)` of out-of-band data. Parse with `unix.ParseSocketControlMessage` and `unix.ParseUnixRights`. Get the major number with `unix.Major(uint64(st.Rdev))`.

- [ ] **Step 4: Run them and see them pass; cross-compile**

Run the Step 2 command, then `GOOS=darwin go build ./internal/instanceexec/ && GOOS=windows go build ./internal/instanceexec/`. Expected: PASS, then no output.

- [ ] **Step 5: Commit**

```bash
git add internal/instanceexec
git commit -m "instance-exec: the tty role takes its terminal over stdin (rootfs plan 6)"
```

---

### Task 8: The agent's pty, its handoff, and the tty start

**Files:**
- Create: `internal/activator/pty_linux.go`, `internal/activator/pty_other.go`
- Modify: `internal/activator/cmdunit.go:37-73` (`CmdSpec.TTY`), `:94-105` (`CmdUnit.Terminal`), `:172-243` (`StartCmd` dispatches on `spec.TTY`)
- Modify: `internal/activator/prepare.go:87`, `:147`, `:158` (`RoleCmd` becomes `instancectl.OneShot(role)`)
- Test: `internal/activator/pty_linux_test.go`, `internal/activator/cmdunit_test.go`

**Interfaces:**
- Consumes: Task 6's `Client.TTY`, `TTYExe`, `TTYStatus`; `edge.SecureUnixListen` (`internal/edge/purge_listen_linux.go:32`); `b.logSocketNamed` (`prepare.go:238`); `b.cmdVars` (`cmdunit.go:124`).
- Produces:
```go
type TTYSpec struct {
    Term       string
    Cols, Rows uint16
}
// CmdSpec gains: TTY *TTYSpec // non-nil: a session; RunDir is unused and Stdout/Stderr must be nil
type Terminal interface {
    io.Reader // the pty master; reads EIO once the tenant's side has closed
    io.Writer
    Resize(cols, rows uint16) error // TIOCSWINSZ on the master: the kernel sends SIGWINCH to the foreground group
    Hangup() error                  // closes the master: SIGHUP to the tenant's session
}
// CmdUnit gains: Terminal() Terminal // nil for a run
const TTYSocketName = "tty"
var ErrNoTTY = errors.New("activator: this box cannot open terminal sessions") // the !linux stub, and a start without a pty
// linux:
func openPTY(cols, rows uint16) (master, slave *os.File, err error)
// /dev/ptmx O_RDWR|O_NOCTTY|O_CLOEXEC; TIOCSPTLCK 0; slave by TIOCGPTPEER (never opened by path); TIOCEXCL on the slave; TIOCSWINSZ on the master
type ttyHandoff struct{ /* listener, slave */ }
func listenTTY(path string, slave *os.File) (*ttyHandoff, error)
func (h *ttyHandoff) Handed() bool // whether the fd went to a root peer
func (h *ttyHandoff) Close() error
var ttyPeerOK = func(c *net.UnixConn) error // SO_PEERCRED uid must be 0: PID 1's exec child connects StandardInput= before it drops to User=carlos
```
For a session, `ttyVars` is `cmdVars` without `CARLOS_RUN_ID` and `CARLOS_RUN_DIR`, plus `TERM=<spec.TTY.Term>` and `CARLOS_SESSION_ID=<spec.RunID>`. The handoff accepts connections until a root peer arrives. Any other peer is closed without a byte or an fd. The root peer gets one `sendmsg` of `TTYHello` with `UnixRights(slave)`, then the agent closes its slave. The tty start writes `launch.tty.json` with argv `[liveLink(host), args...]` for a binary row, and calls `Control.TTY`, or `TTYExe` when `spec.serving` is set. For a rootfs row it writes Plan 2's schema 2 launch (`writeRootfsLaunchFor(p, RoleTTY, 0, host, process, env)`, `Process` `"console"` for `carlos console` and `"cmd"` for `run -it -- <args>`, never an argv) and calls `TTYRootfs` with `StagedImage{Path, Version, Digest}` of the serving image plus `Process: release.ProcessConsole` or `Argv: args` (D3), at Plan 2's `rootfsTier`. A tty unit whose invocation is done without `Handed()` reports as `runs.InterruptedStartFailed`.

- [ ] **Step 1: Write the failing tests**

```go
func TestOpenPTYLocksOutOtherOpeners(t *testing.T) // linux: open("/dev/pts/N") by path as this (non-root) user -> EBUSY (TIOCEXCL); window size reads back cols x rows
func TestTTYHandoffGivesTheFdOnlyToRoot(t *testing.T) // ttyPeerOK stays the production check; the test (non-root) connects first and gets EOF and no SCM_RIGHTS;
//   then the test swaps ttyPeerOK for "uid == os.Getuid()" (not parallel), connects again, receives TTYHello + a tty fd; Handed() true
func TestStartCmdTTYStartsTheTTYRole(t *testing.T) // fake Control: TTY called (never Cmd); launch.tty.json argv[0] == "/opt/carlos/live/<host>"; env has TERM and CARLOS_SESSION_ID, no CARLOS_RUN_DIR, no CARLOS_CONTROL_SOCKET
func TestStartCmdTTYRefusesAFlatRow(t *testing.T) // ErrCmdNotNested; nothing listened or started
func TestStartCmdTTYOnARootfsRow(t *testing.T)     // fake Control: TTYRootfs called with the serving image and Process "console" (or Argv for run -it); launch.tty.json is schema 2 with no argv; TTY and TTYExe never called
func TestTTYUnitStopAndSettleClosesTheMaster(t *testing.T)
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/activator/ -run 'TestOpenPTY|TestTTYHandoff|TestStartCmdTTY|TestTTYUnit' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement**

Put the PTY ioctls in `pty_linux.go`: `unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0)`, `unix.IoctlRetInt(fd, unix.TIOCGPTPEER)` (pass `O_RDWR|O_NOCTTY|O_CLOEXEC` with a raw `unix.Syscall` if `IoctlRetInt` cannot carry the flags), `unix.IoctlSetInt(slave, unix.TIOCEXCL, 0)` and `unix.IoctlSetWinsize`. `pty_other.go` returns `ErrNoTTY`. `cmdUnit` gains `tty *ttyHandoff` and `master *os.File`. `StopAndSettle` closes the master after the cgroup is proven empty.

- [ ] **Step 4: Run them and see them pass; cross-compile**

Run the Step 2 command, then `go test ./internal/activator/ -run 'TestStartCmd|TestCmdUnit' -count=1` and `GOOS=darwin go build ./internal/activator/ && GOOS=windows go build ./internal/activator/`. Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/activator
git commit -m "activator: the session's pty and its handoff to the tty unit (rootfs plan 6)"
```

---

### Task 9: The session joins the instance's writer lifecycle

**Files:**
- Modify: `internal/activator/activator.go:505-516` (the entry gains `tty *cmdHold`), `:2669-2671` (`beginStopLocked` cancels both prepares), `:4660` (the idle check)
- Modify: `internal/activator/cmd.go`:
  - `:91-130`: `cmdHold.role`;
  - `:268-279`: `Release` clears its own slot;
  - `:284-294`: `cmdBusyLocked` becomes `holdBusyLocked(e, role)`;
  - `:300-311`: `cmdHoldsLocked` includes `e.tty`;
  - `:318-327`: `cmdStartInFlightLocked` covers both;
  - `:400-406`: `retryCmdSettlesLocked` covers both;
  - `:449-505`: `RunCmd` picks the slot by `spec.TTY`.
- Test: `internal/activator/cmd_test.go`

**Interfaces:**
- Consumes: Task 8's `CmdSpec.TTY`, `CmdUnit.Terminal`.
- Produces:
```go
var ErrTTYBusy = errors.New("activator: a session is already attached to this instance")
// CmdHandle gains: Terminal() Terminal // the started unit's, nil for a run
// RunCmd(ctx, rt, spec) with spec.TTY != nil: refusals as for a run (ErrCmdClaim, ErrCmdNotInstance, ErrCmdNotNested, *CmdWakeError, *CmdStoppedError),
//   ErrTTYBusy when e.tty is set or an unsettled tty hold is left; it never looks at e.cmd, so a run and a session coexist
```
Every stop path settles a tty hold before replication closes, as for a run: hibernation, `Bounce`, convergence, a failed serving process, the move freeze, agent shutdown, and a swap that retires the session's generation (`interruptCmdsLocked`, `swap.go:645`). While a session is attached, the idle sweep does not stop the entry.

- [ ] **Step 1: Write the failing tests**

```go
func TestEveryStopPathSettlesTheSessionBeforeReplicationCloses(t *testing.T) // TestEveryStopPathSettlesTheRunBeforeReplicationCloses (cmd_test.go:215) run with spec.TTY set; the stop reasons arrive as Interrupted()
func TestRunCmdHoldsTheIdleTimerForASession(t *testing.T)
func TestASessionAndARunCoexist(t *testing.T) // RunCmd(run) then RunCmd(tty) both succeed; a second tty -> ErrTTYBusy; a second run -> ErrCmdBusy
func TestASessionIsInterruptedWhenItsGenerationRetires(t *testing.T) // swap retires gen -> Interrupted() == StopRelease
func TestRunCmdSessionRefusesWithClaimControlArmed(t *testing.T) // ErrCmdClaim
func TestRunCmdSessionWakesAHibernatedInstanceFirst(t *testing.T)
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/activator/ -run 'TestEveryStopPathSettlesTheSession|TestRunCmdHoldsTheIdleTimerForASession|TestASession|TestRunCmdSession' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement the second slot**

Keep one `cmdLeft` list for unsettled holds of either role. `holdBusyLocked(e, role)` counts only that role's holds.

- [ ] **Step 4: Run the package's run and session tests**

Run: `go test ./internal/activator/ -run 'Cmd|Session|Run' -count=1`. Expected: PASS, including every existing `TestRunCmd*`.

- [ ] **Step 5: Commit**

```bash
git add internal/activator
git commit -m "activator: a session is held and settled like a run, beside it (rootfs plan 6)"
```

---

### Task 10: The console's session door (the CLI leg)

**Files:**
- Create: `internal/console/apiinteractive.go`, `internal/console/interactivehub.go`
- Modify: `internal/console/server.go` (`Server.bootID string` minted in `NewServer` from 16 random bytes; `Server.interactive *interactiveHub`); `internal/console/authcli.go:736-740` (register the route beside the run routes)
- Modify: `internal/console/svcroutes_test.go` (`closedDoors`), `testdata/claim-routes.txt`, `claim_invariant_test.go:101` (`claimUnsupported` gains RFS-6-C35 with its reason), `claim_invariant_fixtures_test.go` (a refused fixture beside `:1488`)
- Test: `internal/console/apiinteractive_test.go`

**Interfaces:**
- Consumes: Tasks 2 to 4; `runClassRefusal` (split here, D4), `runMovingMsg`, `runImportMsg`, `runTooManyMsg` and the not-an-instance sentence (`internal/console/apiruns.go:28-70, 178`); `s.cli.instances.allow`; `hostclaim.Incarnation`; `release.Channel`, `release.GetManifest` (`internal/release/release.go:1238, 710`); `s.auditActivity`; `s.bumpSerial`.
- Produces:
```go
// GET /api/cli/apps/{account}/{app}/instances/{host}/interactive, cliRoute with svcrole.Set{}, a WebSocket (interactive.NewServer)
func (s *Server) handleAPIInteractive(w http.ResponseWriter, r *http.Request)
type interactiveHub struct{ /* mu; byID map[string]*hubSession; byHost map[string]string; ended map[string]bool; afterAdmit func(id string) (a test seam, nil in production) */ }
func newInteractiveHub() *interactiveHub
func (h *interactiveHub) live(st provision.InteractiveState, boot string) bool // st.Console == boot and st.ID held here, reserved or active (finding 10)
func (h *interactiveHub) reserve(sess *hubSession)  // byID[sess.id] = sess, not active; before the grant and the admission
func (h *interactiveHub) activate(id string) bool   // a reserved id becomes active: byHost set; false if it was never reserved
func (h *interactiveHub) release(id string)          // drops a reserved, never-active id: no ended mark, since no session started
type hubSession struct {
    id, acct, app, host, incarnation, fleet, by string
    tokenHash [32]byte
    open      interactive.Open // resolved argv
    cli       *websocket.Conn
    attach    chan *boxConn    // Task 11 hands the box's connection here
    pickupBy  time.Time
    active    bool             // false while reserved (finding 10); the box door attaches only to an active session
}
const claimInteractiveUnsupportedMsg = "interactive sessions are not available on this console yet. they need the host-claim launch protocol" // RFS-6-C35
```
Before the upgrade, refusals come as JSON errors, in this order (each its own status):
1. not a person: 404;
2. `apiAccountApp`;
3. host-claim console: 409 RFS-6-C35;
4. rate: 429 `runTooManyMsg`;
5. no bucket: 503 RFS-6-C37; `s.cfg.Key == nil`: 503 RFS-6-C34;
6. host shape or no record: 404 with run's not-an-instance sentence;
7. `instanceClassRefusal`: 409 (every arm of `runClassRefusal` but the fleet one, which this task factors out: `runClassRefusal(rec)` becomes `instanceClassRefusal(rec)` then the fleet arm, unchanged for runs until Task 16; a session is admitted on a fleet box, D4);
8. moving: 409 `runMovingMsg`;
9. setting off: 409 RFS-6-C27;
10. uncommitted import: 409 `runImportMsg`;
11. a live marker: 409 RFS-6-C32.

After the upgrade:
1. Clear the deadlines `ReadTimeout` left on the hijacked connection (`ws.SetDeadline(time.Time{})`; the console's server sets `ReadTimeout` 5 minutes, `internal/console/httpserver.go:20`).
2. Read the `Open` frame within `OpenWait`. It must pass `Normalized().Check()`, else End refused RFS-6-C36. A `console` process resolves to the argv of `Processes["console"]` in the manifest of the version the record's channel serves, else End refused RFS-6-C33.
3. Mint the id and the token, and **reserve the session in the hub** (`s.interactive.reserve(sess)`, finding 10). From here until step 6, every failure releases the reservation (`release(id)`, deferred and disarmed by a successful `activate`), and the steps' store calls run under a context bounded by `interactive.OpenWait`, so a reservation never outlives its admission.
4. Sign the grant (Attach is `interactive.AttachURL(s.cfg.Origin, id)`) and `Put` it at `GrantKey`.
5. Admit on the record (`Console: s.bootID`, `PickupBy: now+60s`, `Live: func(st provision.InteractiveState) bool { return s.interactive.live(st, s.bootID) }`). Because the id is already reserved, any other admission on this console that reads this marker, from the moment the CAS lands, finds it live and is refused with RFS-6-C32; a session of another console boot is dead by `Console`, as before. A refusal deletes the grant, releases the reservation, writes no audit row and ends with its sentence.
6. `activate(id)` (the hub's `afterAdmit` seam runs just before it), bump the serial, write the `interactive-start` audit row (`Detail` JSON: id, argv, process, version), and send Status `waiting`.
7. Wait for the box until `PickupBy`, else End expired, ending as below.
8. The CLI closing before the box attaches ends the session as cancelled.

Every end after step 6 clears the marker by `InteractiveClear(id)`, deletes the grant, writes the `interactive-end` audit row (`Detail` JSON: id, reason, refused, exit, started, ended, box), and marks the id ended in the hub.

- [ ] **Step 1: Write the failing tests** (real `Server`, `httptest`, `DirStore`, a WebSocket client from `interactive.Dial`)

```go
func TestInteractiveRefusalsInOrder(t *testing.T) // one sub-test per refusal 1-11, each asserting status and exact sentence, and that nothing was written: no record change, no grant object, no audit row, no serial bump
func TestInteractiveAdmitsAFleetInstance(t *testing.T) // a rootfs record on fleet/home: admitted (waiting); a carlos run on the same record is still refused with the fleet sentence (until Task 16)
func TestInteractiveRefusedWhenTheAppDisallows(t *testing.T) // C9, console half: setting off -> 409 RFS-6-C27; turning it on admits the same request
func TestInteractiveAdmitsAndWaits(t *testing.T) // record has the marker with Console == bootID; grant verifies under ReleasePub with Attach == origin+"/api/box/interactive/"+id; audit interactive-start; first frame Status waiting
func TestConsoleProcessResolvesFromTheManifest(t *testing.T) // Open{Process:"console"} -> hub session argv == manifest's console command; a manifest without one -> End refused, Detail RFS-6-C33
func TestPickupWindowExpiresTheSession(t *testing.T) // PickupBy shortened through a hub field: End{Reason: expired}; marker cleared; grant deleted; audit end "expired"; a new request is admitted
func TestAdmissionReplacesAMarkerFromAnotherConsoleBoot(t *testing.T) // a marker with Console "old" -> admitted, marker replaced
func TestTwoSessionsRaceOneAdmission(t *testing.T) // two clients at once -> one waiting, one 409 RFS-6-C32 naming the first's caller
func TestAdmissionHoldsItsReservationUntilRegistered(t *testing.T) // finding 10: hub.afterAdmit blocks A after its record CAS, before activate.
//   (a) B arrives now: 409 RFS-6-C32 naming A's caller, before the upgrade.
//   (b) B is held (a seam) after its own pre-upgrade check, which ran before A's CAS, and released once A's CAS lands: End refused, Detail RFS-6-C32.
//   Then A is released: Status waiting; the record's marker still names A's id; one interactive-start audit row in all; B wrote no grant that survives.
func TestAFailedAdmissionReleasesItsReservation(t *testing.T) // a Move set on the record between the pre-upgrade check and the admission: End refused with runMovingMsg; the hub holds no entry for the id; the grant is deleted; no audit row; after the move clears, a new request is admitted
func TestCancelledBeforePickup(t *testing.T) // CLI closes while waiting -> marker cleared, audit end "cancelled"
func TestTheSessionOutlivesTheServersReadTimeout(t *testing.T) // NewHTTPServer with ReadTimeout 200ms: a session idle 500ms still receives frames
func TestInteractiveOnAHostClaimConsole(t *testing.T) // 409 RFS-6-C35 before any read
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/console/ -run 'TestInteractive|TestConsoleProcess|TestPickupWindow|TestAdmissionReplaces|TestAdmissionHolds|TestAFailedAdmission|TestTwoSessions|TestCancelledBeforePickup|TestTheSessionOutlives' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement the door and the hub's CLI half**

- [ ] **Step 4: Census, then run**

- Add `"GET /api/cli/apps/{account}/{app}/instances/{host}/interactive"` to `closedDoors`.
- Add the route to `claim-routes.txt`.
- Add a refused fixture: `claimRefusedAPI(http.MethodGet, "/api/cli/apps/bab/shop/instances/shop.example.com/interactive", "")`, status 409, msg `claimInteractiveUnsupportedMsg`.
- Add `claimUnsupported[claimInteractiveUnsupportedMsg] = "a session launches a tty unit the claim's isolated root protocol has no reservation for (#250); every session route refuses before it reads anything"`.

Run: the Step 2 command, then `go test ./internal/console/ -run 'TestEveryCLIDoorNamesItsRoles|TestClaimConsoleRouteCensus|TestClaimConsoleMutationInvariant' -count=1`. Expected: PASS.

- [ ] **Step 5: Commit** (built list: RFS-6-C27, C32 to C37)

```bash
git add internal/console
git commit -m "console: the interactive session door, admission and audit (rootfs plan 6)"
```

---

### Task 11: The console's box door, the splice, the sweep

**Files:**
- Create: `internal/console/apiinteractivebox.go`; Modify: `internal/console/interactivehub.go`
- Modify: `internal/console/server.go` (register `GET /api/box/interactive/{id}` with `registerRoute`)
- Modify: `internal/console/runsweep.go:73` (an interactive phase in `runSweepPass`; housekeeping deletes orphan grants)
- Modify: `testdata/claim-routes.txt`, `claim_invariant_fixtures_test.go` (refused fixture)
- Test: `internal/console/apiinteractivebox_test.go`, `internal/console/runsweep_test.go`

**Interfaces:**
- Consumes: Task 10's hub; `findFleetBox` (`internal/console/fleets.go:104`) and `openRegistry`; `registry.FleetPlacement`.
- Produces:
```go
func (s *Server) handleBoxInteractive(w http.ResponseWriter, r *http.Request)
type boxConn struct{ ws *websocket.Conn; box string }
func fleetIdentityOK(reg consoleRegistry, name, token, wantFleet string) bool // name "<fleet>/<label>", fleet == wantFleet, box active, sha256(token) equals TokenHash (constant time)
func (h *interactiveHub) splice(ctx context.Context, sess *hubSession, box *boxConn) interactive.End
func (s *Server) interactiveSweep(ctx context.Context, recs []provision.Record, now time.Time)
```
The box door:
1. A host-claim console answers 409 RFS-6-C35.
2. An id failing `ValidID`, an id not in the hub or only reserved there (not yet `active`), a wrong `X-Carlos-Session-Token`, or a fleet-placed record without a valid fleet identity of the record's fleet (`Authorization: Bearer` and `Carlos-Tunnel-Name`, the store door's headers) all get the same `http.NotFound`.
3. A second attach gets 409.
4. Otherwise it upgrades and hands the connection to the session.

These are box diagnostics, not human text. The box's label is the fleet name's label, or the `X-Carlos-Box` header for a platform box, used only in End and audit.

The splice:
1. Send `Open` to the box.
2. Box to CLI: forward `KindStatus`, `KindData` and the box's `KindEnd`. CLI to box: forward `KindData` and `KindResize`. Answer `KindAlive` per leg; it is never forwarded.
3. Every `Send` is synchronous on its own goroutine, one frame at a time, so a slow reader stalls its writer and nothing queues.
4. Each leg's read deadline is `KeepaliveLost`, refreshed on every frame. The console sends `KindAlive` to both legs every `KeepaliveEvery`.
5. Endings:
   - CLI gone: send End hangup to the box, then wait up to `HangupGrace + 30s` for the box's End.
   - Box gone: End lost to the CLI.
   - Past `MaxDuration + 1 minute`: End limit to both.
   - Otherwise the box's End is the session's end.

The sweep phase:
- A marker whose `Console != s.bootID`, or that is past `PickupBy` and not held in the hub, is cleared by `InteractiveClear` and its grant deleted. An `interactive-end` row with reason `lost` is written unless the hub has the id as ended.
- Housekeeping deletes `interactive/*.json` grants older than `runs.KeepFor` that no record names, but only on a read that saw every record (as the run orphan phase does).

- [ ] **Step 1: Write the failing tests**

```go
func TestBoxDoorRefusesWithoutTheToken(t *testing.T) // wrong token, unknown id, bad id -> 404, and the CLI still waits
func TestBoxDoorNeedsTheFleetsOwnCredential(t *testing.T) // fleet record: no credential -> 404; another fleet's box -> 404; a detached box -> 404; the right box -> attached
func TestBoxDoorTakesOneBox(t *testing.T) // second attach -> 409
func TestSpliceCarriesBothWays(t *testing.T) // CLI data reaches the box; box data, status and end reach the CLI; resize reaches the box as 4 bytes
func TestSpliceAppliesBackpressure(t *testing.T) // a CLI that stops reading: after the transport's buffers fill, the box's Send blocks; the hub's heap growth while the box pushes 64 MiB stays below 4 MiB (runtime.ReadMemStats delta)
func TestCLIGoneHangsUpTheBox(t *testing.T) // close CLI -> box receives End{Reason: hangup}
func TestBoxGoneEndsTheCLIAsLost(t *testing.T)
func TestSilentLegIsLost(t *testing.T) // keepalive bounds shortened through hub fields
func TestSweepClearsMarkersOfOtherBoots(t *testing.T) // marker Console "old" -> cleared, grant deleted, one audit row "lost"; a marker held in the hub is left alone
func TestSweepDeletesOrphanGrants(t *testing.T)
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/console/ -run 'TestBoxDoor|TestSplice|TestCLIGone|TestBoxGone|TestSilentLeg|TestSweepClearsMarkers|TestSweepDeletesOrphanGrants' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement the door, the splice and the sweep phase**

- [ ] **Step 4: Census, then run**

Add `route GET /api/box/interactive/{id}` to `claim-routes.txt`, and a refused fixture: `claimRefusedAPI(http.MethodGet, "/api/box/interactive/tty_aaaaaaaaaaaaaaaaaaaaaaaaaa", "")`, 409, `claimInteractiveUnsupportedMsg`. Run the Step 2 command, then `go test ./internal/console/ -run 'TestClaimConsoleRouteCensus|TestClaimConsoleMutationInvariant|TestRunSweep' -count=1`. Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/console
git commit -m "console: the box door and the splice; the sweep clears dead sessions (rootfs plan 6)"
```

---

### Task 12: The box's session worker

**Files:**
- Create: `internal/host/interactive.go`
- Modify: `internal/host/agent.go:613` (arm beside `armRunsPass`), `:1646` (`withInteractiveHook` beside `withRunsHook`), `:3613` and `internal/host/changeindex.go:296` (`runInteractivePass` beside `runRunsPass`)
- Test: `internal/host/interactive_test.go`, `internal/host/interactive_e2e_linux_test.go`

**Interfaces:**
- Consumes: Task 2 (frames, grant); Task 3 (`InteractiveSeen`); Task 4 (`appconfig.GetInteractive`); Task 9 (`RunCmd` with `TTY`, `CmdHandle.Terminal`); `runLauncher`, `owned` (`internal/host/runs.go:22-27, 132-140`); `openDeployStore`; `release.ParsePublicKey(getenv("CARLOS_RELEASE_PUBKEY"), …)`; `runRefusedWords` (`internal/host/runevents.go:65`).
- Produces:
```go
type interactiveWorker struct {
    store   release.Store
    routes  func(host string) (*registry.Route, error)
    launch  runLauncher
    pub     ed25519.PublicKey
    box     string
    fleet   func() (name, token string, ok bool) // CARLOS_TUNNEL_NAME/_TOKEN when set
    allowed func(ctx context.Context, acct, app string) (bool, error) // appconfig.GetInteractive
    dial    func(ctx context.Context, url, origin string, h http.Header) (*websocket.Conn, error) // interactive.Dial
    events  activator.EventSink
    now     func() time.Time
    idle, max, grace time.Duration // the interactive constants; tests shorten them
    // mu; noted map[host]provision.Record; seen map[id]bool; active map[host]*sessionRun
}
func newInteractiveWorker(...) *interactiveWorker
func (w *interactiveWorker) note(rec provision.Record) // InteractiveSeen: remember, never block
func (w *interactiveWorker) pass(ctx context.Context)
func armInteractivePass(svc *activator.Service, reg *registry.Registry, events activator.EventSink)
func withInteractiveHook(cfg provision.ReconcileConfig) provision.ReconcileConfig
func runInteractivePass(ctx context.Context)
func sessionStartedLine(id, by string) string                 // RFS-6-C48
func sessionEndedLine(id string, e interactive.End) string    // RFS-6-C49 to C57
```
For each noted record, `consider` checks, in this order:
1. The row is owned (`runsWorker.owned`'s rule), else ignore.
2. The marker's id is not seen yet.
3. Read the grant at `GrantKey` and verify it under `pub`. A forged or unreadable grant is logged once and ignored, and the box never dials.
4. Account, app and host match the record, and `now` is before `PickupBy`, else ignore.
5. Dial `grant.Attach` with `X-Carlos-Session-Token: grant.Token` and `X-Carlos-Box`, plus the fleet credential when `fleet()` is ok.
6. Read `Open` within `OpenWait`.

Then it refuses over the connection, as End refused, for:
- an incarnation that differs from the record's (`incarnation`);
- `allowed` answering false (`off`);
- `rec.ImportUncommitted()` (`import`);
- `RunCmd` errors: `ErrCmdClaim` is `claim`, `ErrCmdNotNested` is `flat`, `*CmdWakeError` is `wake` with its member-safe reason in `Detail`, `ErrTTYBusy` is `busy`.

A newer session id for a host whose session this worker still runs ends the old one first, as `replaced`. Before `RunCmd`, the worker sends Status `starting`; after it returns a handle, Status `started` and the `opened` log line.

The bridge:
- master to `KindData` (reads of at most 32 KiB);
- `KindData` to the master, resetting the idle timer;
- `KindResize` to `Terminal().Resize`;
- `KindAlive` both ways every `KeepaliveEvery`, with the read deadline at `KeepaliveLost`.

Endings:
- The master reads EIO, then `Poll` reports done: End exited, with `Exit` from `ExecMainStatus`, after the last output frame.
- Idle or max reached, a console End hangup, or the connection lost: `Hangup()`. If `Poll` is not done within `grace`, `Stop`.
- The handle's `Interrupted()` reason: End interrupted, with the reason in `Detail`.
- After every end: `Stop`, `Release`, and the `ended` log line.

The worker never writes the bucket.

- [ ] **Step 1: Write the failing tests**

```go
func TestInteractiveWorkerIgnoresAForgedGrant(t *testing.T) // grant signed by another key -> dial never called, launcher never called
func TestInteractiveWorkerRefusesWhenTheAppDisallows(t *testing.T) // C9, box half: allowed false -> End{Refused: "off"} on the connection; launcher.RunCmd never called
func TestInteractiveWorkerMapsLaunchRefusals(t *testing.T) // ErrCmdClaim -> claim, ErrCmdNotNested -> flat, *CmdWakeError -> wake + Detail, ErrTTYBusy -> busy
func TestInteractiveWorkerOnlyActsOnOwnedRows(t *testing.T)
func TestInteractiveWorkerPresentsTheFleetCredential(t *testing.T) // fleet ok -> Authorization "Bearer tok" and Carlos-Tunnel-Name "f/box-a" on the dial
func TestInteractiveWorkerEndsAnIdleSession(t *testing.T) // idle 50ms -> Hangup then End idle
func TestInteractiveWorkerHangsUpThenStops(t *testing.T) // console End hangup -> Hangup(); unit not done within grace -> Stop() called
func TestInteractiveWorkerReportsAnInterruption(t *testing.T) // Interrupted() "the instance was restarted" -> End interrupted, Detail that text
func TestInteractiveWorkerWritesNothingToTheBucket(t *testing.T) // a store wrapper failing every Put/Delete; a full session still ends exited
func TestInteractiveSessionEndToEnd(t *testing.T) // linux, interactive_e2e_linux_test.go: a real console.Server on httptest and a real worker;
//   the launcher fake's Terminal is a real pty whose slave runs /bin/cat (started by the test); a client from interactive.Dial
//   opens the session, sends "hello\r", reads "hello"; sends a resize and the slave's TIOCGWINSZ reads it back; sends 0x04, gets End exited 0;
//   the audit has interactive-start and interactive-end; the record has no marker afterwards
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/host/ -run 'TestInteractiveWorker|TestInteractiveSessionEndToEnd' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement the worker and wire it**

Arm it only with an activator, a registry, a store and a parseable `CARLOS_RELEASE_PUBKEY`. Otherwise log `agent: interactive sessions disabled: <why>` once.

- [ ] **Step 4: Run them and see them pass**

Run the Step 2 command and `go test ./internal/host/ -run 'TestRuns|TestReconcileHooks' -count=1`. Expected: PASS.

- [ ] **Step 5: Commit** (built list: RFS-6-C48 to C57)

```bash
git add internal/host
git commit -m "agent: the box's interactive session worker (rootfs plan 6)"
```

---

### Task 13: The CLI, `carlos run -it` and `carlos console`

**Files:**
- Create: `interactive_cli.go`, `interactive_term_unix.go` (`//go:build linux || darwin`), `interactive_term_linux.go`, `interactive_term_darwin.go` (the termios ioctl numbers), `interactive_term_other.go` (`//go:build !linux && !darwin`)
- Modify: `run.go:28-32` (usage gains RFS-6-C01), `:41-88` (`runOpts.interactive`; flags `it` and `interactive`; RFS-6-C03 to C05), `:757-790` (`runRun` hands `-it` to `runSession`)
- Modify: `main.go:90` (`case "console": runConsole(args)`)
- Test: `interactive_cli_test.go`, `run_test.go`

**Interfaces:**
- Consumes: Task 2's `Dial`, frames, `WebSocketURL`; `resolveMode`, `resolvedAccount`, `resolvedApp`, `apiPath`, `printUsing`, `sess.c.base`, `sess.c.token` (`auth.go:391-395`).
- Produces:
```go
type terminal interface {
    MakeRaw() (restore func() error, err error)
    Size() (cols, rows uint16, err error)
    Resizes() (<-chan struct{}, func()) // SIGWINCH on unix
    IsTerminal() bool                    // stdin and stdout both
}
func newTerminal(in, out *os.File) terminal // !linux&&!darwin: IsTerminal false, MakeRaw returns errTermUnsupported (RFS-6-C07)
type sessionClient struct {
    dial func(ctx context.Context, url, origin string, h http.Header) (*websocket.Conn, error)
    term terminal
    in   io.Reader; out, errw io.Writer
}
func runSession(ctx context.Context, c sessionClient, url, origin, token, host, app string, open interactive.Open) int
func sessionExit(host, app string, e interactive.End) (code int, line string)
func runConsole(args []string)
```
`runSession`:
1. Refuse when `!term.IsTerminal()` (RFS-6-C06, exit 2).
2. Dial `WebSocketURL(origin + apiPath(acct, app, "/instances/<host>/interactive"))` with `Authorization: Bearer <token>`. A failed dial is RFS-6-C16, exit 1. An HTTP refusal before the upgrade prints the console's sentence, exit 2.
3. Send `Open`, with Term from `$TERM` and the terminal's size.
4. Print Status lines (C13 to C15) to stderr before raw mode.
5. Enter raw mode on `started`.
6. Bridge stdin to `KindData` (4 KiB reads), `KindData` to stdout, and resizes to `KindResize`, with keepalives.
7. On every exit path, restore the terminal first, then print `sessionExit`'s line and exit with its code.

A Ctrl-C before `started` (cooked mode, SIGINT) closes the connection and exits 130 with RFS-6-C23. After `started`, Ctrl-C and Ctrl-D are bytes for the remote terminal. SIGTERM or SIGHUP to the CLI restores the terminal and closes the connection.

Exit codes from `sessionExit`:

| End | code | line |
|---|---|---|
| exited | the command's status | none |
| idle / limit | 124 | C19 / C20 |
| interrupted / lost | 125 | C21 / C22 |
| cancelled | 130 | C23 |
| expired | 3 | C18 |
| refused by the box (`flat`, `claim`, `wake`, `off`, `incarnation`, `import`, `busy`, other) | 3 | C24, C25, C26, C27, C28, C29, C30, C31 |
| refused by the console (Detail set) | 2 | the Detail sentence |
| the console connection lost (no End) | 1 | C17 |

- [ ] **Step 1: Write the failing tests** (a fake `terminal` and an `httptest` WebSocket server playing the console)

```go
func TestParseRunArgsInteractive(t *testing.T) // "-it" and "--interactive" set it; with --file -> RFS-6-C03; --timeout given -> C04; --follow -> C05; no "--" command -> usage
func TestRunConsoleTakesNoCommand(t *testing.T) // RFS-6-C11
func TestSessionRefusesWithoutATerminal(t *testing.T) // RFS-6-C06, exit 2, no dial
func TestSessionSendsOpenAndBridges(t *testing.T) // Open has argv, TERM from env ("" -> xterm-256color), size from the terminal; stdin bytes arrive as KindData; KindData lands on stdout
func TestSessionForwardsResizes(t *testing.T)
func TestSessionExitCodes(t *testing.T) // table over sessionExit: every row above
func TestSessionRestoresTheTerminalOnEveryExit(t *testing.T) // Review Focus 1: End exited, End refused after started, connection dropped, SIGTERM via the signal channel, a panic in the stdin copier: restore called once each time, before the last line
func TestConsoleSendsTheConsoleProcess(t *testing.T) // carlos console -> Open{Process: "console", Argv: nil}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test . -run 'TestParseRunArgsInteractive|TestRunConsole|TestSession|TestConsoleSendsTheConsoleProcess' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement**

On unix, raw mode clears `ICANON|ECHO|ISIG|IEXTEN|IXON|ICRNL|OPOST` and sets `VMIN=1`, `VTIME=0`, the `cfmakeraw` set, through `unix.IoctlGetTermios`/`IoctlSetTermios`. The request numbers are `unix.TCGETS`/`TCSETS` on linux and `unix.TIOCGETA`/`TIOCSETA` on darwin. Size comes from `unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)`.

- [ ] **Step 4: Run them and see them pass; cross-compile the CLI**

Run the Step 2 command, then `GOOS=windows go build . && GOOS=darwin go build .`. Expected: PASS, then no output.

- [ ] **Step 5: Commit** (built list: RFS-6-C01 to C31)

```bash
git add interactive_cli.go interactive_cli_test.go interactive_term_*.go run.go run_test.go main.go
git commit -m "cli: carlos run -it and carlos console (rootfs plan 6)"
```

---

### Task 14: Docs

**Files:**
- Modify: `docs/site/cli.md` (`### carlos run` gains RFS-6-C58 and C61; a new `### carlos console` section, RFS-6-C59; `carlos apps set` gains RFS-6-C60)

**Interfaces:**
- Consumes: the approved rows.
- Produces: the `### carlos console` heading `internal/docsite` requires for the new verb.

- [ ] **Step 1: Run the docsite gate and see it fail**

Run: `go test ./internal/docsite/ -count=1`
Expected: FAIL, because `console` is a dispatch verb with no heading on the CLI page.

- [ ] **Step 2: Write the sections from the approved rows, with fenced examples that use only real verbs**

```sh
carlos apps set shop --interactive on
carlos run -it --app shop --instance shop.example.com -- bin/rails console
carlos console --app shop --instance shop.example.com
```

- [ ] **Step 3: Run the docsite gate and the copy gate**

Run: `go test ./internal/docsite/ -count=1` and the series copy gate (Plan 1 Task 1's test, `-run` its name). Expected: PASS, with every RFS-6 id built and applied, and no em dash.

- [ ] **Step 4: Commit** (built list: RFS-6-C58 to C61)

```bash
git add docs/site/cli.md
git commit -m "docs: interactive sessions (rootfs plan 6)"
```

---

### Task 15: Production-wired witnesses for C9, and the dev-box checklist

**Files:**
- Create: `internal/host/interactive_rootrunner_linux_test.go` (`//go:build linux && rootrunner`, the pattern of `internal/host/dbreads_rootrunner_linux_test.go:1-60`)

**Interfaces:**
- Consumes: everything above; the root runner (role `carlos-root-runner`, `root-runner.py`).
- Produces: the witness; nothing for later tasks.

- [ ] **Step 1: Write the witness**

```go
// Real units installed by ensureSystemUnits into /etc; the real control service; this test binary at /opt/carlos/carlos
// and as the live link of two instances, a.example.com and b.example.com, both nested; the agent half as carlos in a child process.
func TestInteractiveSessionIsInsideTheInstance(t *testing.T)
//  1. StartCmd(TTY) for a.example.com through the real ExecBackend; the payload (this binary, argv "session-payload") runs on the pty and prints a report
//  2. the report's /proc/self/cgroup line ends in carlos-instances-a.example.com.slice/carlos-instance-tty@a.example.com.service   (slice, C5/C9)
//  3. readdir(/data/instances) lists only a.example.com's id; /opt/carlos/live holds only a.example.com   (namespace)
//  4. readdir(/dev/pts) is empty and open(/dev/ptmx) fails   (pts-private)
//  5. tty -s succeeds on fd 0, and fd 0 is the agent's pty (same TIOCGPTN as the master)
//  6. from a session on b.example.com, open("/dev/pts/<a's N>") fails with ENOENT; from the host as carlos it fails with EBUSY (TIOCEXCL)
//  7. a non-root connect to a.example.com's tty.sock before PID 1 gets no fd, and the unit still starts
func TestInteractiveSessionRefusedWhenTheAppDisallows(t *testing.T)
//  the box worker against the real activator with app config interactive=false: End refused "off"; systemctl shows no carlos-instance-tty@ unit ever started (C9)
```

- [ ] **Step 2: Run it on the root runner**

Run on the runner: `go test -tags rootrunner ./internal/host/ -run 'TestInteractiveSession' -count=1 -v`
Expected: PASS, with the report lines in the log. If an assertion fails, fix the template or code in its task; do not edit the witness.

- [ ] **Step 3: The dev-box checklist** (after merge and roll, dev first)

1. `carlos apps set <app> --interactive on` as an owner. Then `carlos run -it` against a nested binary instance, and against a rootfs instance on a dev fleet box (the R10 box only with Paul's approval of this use: R10 covers Plans 2 and 4's checks).
2. In the session, run `cat /proc/self/cgroup` and `ls /data/instances /dev/pts`. Expected: the instance's own slice, its own directory, an empty `/dev/pts`.
3. Resize the window and see the REPL redraw. Press Ctrl-C in `sleep 100` and get the prompt back. Press Ctrl-D in `rails console` and see the CLI exit 0.
4. Pull the network for 60 s. Expected: the CLI says RFS-6-C17, and `systemctl list-units 'carlos-instance-tty@*'` on the box is empty within two minutes.
5. Leave a session idle 30 minutes. Expected: exit 124, RFS-6-C19.
6. Open a session on a hibernated instance. Expected: it wakes first and does not hibernate while the session is open.
7. Run `carlos restart` during a session. Expected: exit 125, "the instance was restarted".
8. `carlos console` on an app with no declared console. Expected: RFS-6-C33, exit 2.
9. Turn the setting off. Expected: RFS-6-C27.
10. `carlos logs` shows the open and end lines. The audit shows `interactive-start` and `interactive-end` with who, which instance and the exit.

- [ ] **Step 4: Cross-compile once**

Run: `GOOS=darwin go build ./... && GOOS=windows go build ./... && GOOS=linux GOARCH=arm64 go build ./...`. Expected: no output.

- [ ] **Step 5: Commit**

```bash
git add internal/host/interactive_rootrunner_linux_test.go
git commit -m "witness: an interactive session is inside its instance (rootfs plan 6)"
```

---

### Task 16: `carlos run` on fleet boxes over the box door (Paul's ruling R7)

A fleet box cannot make a run's bucket writes (the pickup CAS on the record, the `runs/<id>/out/` chunks, `result.json`: the store door refuses them, Plan 3 D4). This task carries the run over the same box-dials-the-console door a session uses: the console signs a grant per run, the box dials, and the console makes every bucket write on the box's behalf. The CLI, `request.json`, the record's `ActiveRun` and the output the CLI polls are unchanged, so `carlos run` behaves on a fleet box as it does anywhere else. Platform and single-tenant boxes keep today's bucket path.

**Files:**
- Modify: `internal/interactive/grant.go` (`Grant.Kind`), `interactive.go` (the run constants and keys); tests beside them
- Create: `internal/console/apirunsbox.go`, `internal/console/apirunsbox_test.go`; Modify: `internal/console/apiruns.go` (admission writes the grant for a fleet-placed record; `runClassRefusal` loses its fleet arm), `internal/console/interactivehub.go` (run relays beside sessions), `internal/console/runsweep.go` (expire unattached relays), `server.go` (register `GET /api/box/runs/{id}`), `testdata/claim-routes.txt`, `claim_invariant_fixtures_test.go`
- Modify: `internal/host/runexec.go`, `internal/host/runs.go` (the runs worker's writes go through a `runSink`; a fleet box uses the relay sink); Create: `internal/host/runrelay.go`, `internal/host/runrelay_test.go`
- Modify: `docs/site/cli.md` (strike RFS-3-C28's sentence, write RFS-6-C62), the series deck (strike RFS-3-C28, add RFS-6-C62 to C64), `approved_rootfs_copy_test.go`

**Interfaces:**
- Consumes: Task 2's `Grant`, `SignGrant`, `VerifyGrant`, `MintToken`, `TokenMatches`, `DialFrame`, `SendFrame`/`Receive` at `RunMaxFrame`; Task 11's `fleetIdentityOK` and box-door shape; Task 12's dial (`fleet()` credential, `X-Carlos-Box`); `runs.RequestKey`, `ChunkKey`, `ResultKey`, `runs.Result`, `runs.PickupWindow`; the existing run admission (`apiruns.go`) and the box's `runsWorker` (`internal/host/runexec.go:127-470`).
- Produces:
  ```go
  // internal/interactive
  const (KindSession = "session"; KindRun = "run")          // Grant.Kind; "" reads as KindSession (Task 2's grants)
  const RunAttachPathPrefix = "/api/box/runs/"
  func RunGrantKey(acct, app, runID string) string           // runs.Prefix(acct, app, runID) + "grant.json"
  func RunAttachURL(origin, runID string) string
  // Grant gains Kind string `json:"kind,omitempty"`; VerifyGrant checks ID by kind (ValidID for a session,
  // runs.ValidID for a run) and Attach's prefix by kind. The signature domain is unchanged; Kind is inside the payload.
  // The run relay's connection runs at RunMaxFrame at both ends (Task 2; finding 11): the box dials with DialFrame(..., RunMaxFrame)
  // and sends with SendFrame(..., RunMaxFrame); handleBoxRun sets ws.MaxPayloadBytes = RunMaxFrame after the upgrade. Sessions keep MaxFrame.
  // Frames, in order (finding 12):
  //   box -> console: KindOpen, a RunHello, first and once;
  //   console -> box: KindStatus, a RunPicked: State RunStatePicked once the pickup CAS has landed, or RunStateNotPicked when it has not;
  //   box -> console, only after picked: KindData, each RunChunkHeader bytes (seq uint64 big-endian, stream byte runs.StreamOut or
  //     runs.StreamErr, 3 zero bytes) then one chunk body of 1..runs.ChunkBytes bytes, so a full chunk is one frame; then KindEnd with a runs.Result JSON;
  //   KindAlive both ways, as for sessions.
  type RunHello struct {
      Schema int    `json:"schema"` // 1
      Run    string `json:"run"`    // must equal the door path's id
      Box    string `json:"box"`    // runsWorker.box (BoxLabel()), stored as RunState.Box
      Boot   string `json:"boot"`   // runsWorker.boot (newBootID(), this agent process's id), stored as RunState.BootID; never the record's incarnation
  }
  type RunPicked struct {
      State    string    `json:"state"` // RunStatePicked or RunStateNotPicked
      Box      string    `json:"box,omitempty"`
      Boot     string    `json:"boot,omitempty"`
      Deadline time.Time `json:"deadline,omitempty"`
  }
  const (RunStatePicked = "picked"; RunStateNotPicked = "not-picked")
  // internal/console
  func (s *Server) handleBoxRun(w http.ResponseWriter, r *http.Request) // the box door for runs: Task 11's refusals and credential rule
  func (s *Server) relayRun(ctx context.Context, rel *runRelay, box *boxConn) // performs, as the box would: the pickup transition, each chunk Put, result.json, the finish transition
  // internal/host
  type runSink interface {
      // Pickup answers the record the run launches from: bucketRunSink's is SetRecordRun(RunPick) with pickedAnyway's read-back, as today;
      // relayRunSink's is the record read back after the console's RunPicked (the rules below).
      Pickup(ctx context.Context, rec provision.Record, req runs.Request) (*provision.Record, error)
      Chunk(ctx context.Context, seq int64, stream string, body []byte) error
      Finish(ctx context.Context, rec provision.Record, req runs.Request, res runs.Result) error
  }
  type bucketRunSink struct{ /* today's writes, moved behind the interface unchanged */ }
  type relayRunSink struct{ /* one dialed connection; never touches the store */ }
  func (w *runsWorker) sinkFor(ctx context.Context, rec provision.Record, req runs.Request) (runSink, error) // fleet box: verify the grant at RunGrantKey and dial; else bucketRunSink
  ```

Rules:
- The console writes a run grant only for a fleet-placed record, at admission, after `request.json` and before the record's `ActiveRun` (so a box that sees the run sees its grant); a record off a fleet gets none and its box uses the bucket path exactly as today.
- A box picks the relay when it is a fleet box (`resolveFleetIdentity` succeeds); it reads `request.json`, input files (`runs.InputKey`) and the record through the door as today, since all are readable there. A grant that does not verify, or names another account, app, host or run, is ignored, logged once, and the run expires at its pickup window (the console's existing expiry). It never falls back to bucket writes, which the door refuses anyway.
- Cancellation stays the record's (`cancelRequested`): the box reads it as today.
- The console's relay is what makes the writes, through the same record transitions the box would call (`runFinishOurs`'s rule, with the box label and boot ID from the hello), so the record's run history, `carlos run --follow` and the audit rows are identical for both paths.
- **The pickup (finding 12).** The boot ID and the incarnation are different values and travel separately. The boot ID is the box agent process's id (`newBootID`, `internal/host/runs.go:77`): `RunPick` stores it and `launchable` (`runexec.go:327`) and `runFinishOurs` compare it. It reaches the console only in the `RunHello`. The incarnation names the instance's life (`recordIncarnation`): it is in `request.json` and the record, both of which the box reads through the door as today, and `execute` still compares them and reports `RefusedIncarnation` through the relay. It is never in the hello and never stands in for the boot.
  1. The box sends `RunHello{1, id, w.box, w.boot}` as its first frame.
  2. The console refuses (closes; a diagnostic, logged) a hello whose `Run` is not the path's id or whose `Box` or `Boot` is empty or longer than 128 bytes. Otherwise it reads `request.json` and runs `provision.SetRecordRun(..., provision.RunPick(id, hello.Box, hello.Boot, now.Add(req.Timeout())))`. An error is followed by a read-back with `pickedAnyway`'s rule (the run is this box's when `ActiveRun` names the id, `Box == hello.Box`, `BootID == hello.Boot`, state picked or cancel), because a CAS that landed can answer an error.
  3. A landed pickup is acknowledged with `RunPicked{RunStatePicked, hello.Box, hello.Boot, deadline}`; anything else with `RunPicked{State: RunStateNotPicked}`, and the console closes.
  4. The box starts nothing until it has `RunStatePicked` naming its own box and boot, within `interactive.OpenWait`, and has then read the record through the door and found it naming the run as its own under the same rule. Not picked, a mismatch, silence or a dropped connection: it closes, forgets the run and writes no result; whoever holds the run ends it. Only then does the worker call `w.start(exec)`, and `launchable` passes because the record carries this box's own box and boot.
  5. After a landed pickup, a box connection that drops before the box's `KindEnd` makes the console write the result itself, `runs.Result{Interrupted: runs.InterruptedLost}` with the last seq it stored, and the finish transition under the hello's box and boot, so the run does not wait for `runs.LostAfter`. The box, for its part, stops a run whose relay dropped (RFS-6-C64).
- Claim control: unchanged; a claim-armed box refuses as today (`ErrCmdClaim`), and a host-claim console refuses the box door with RFS-6-C35.

- [ ] **Step 1: Write the failing tests**

```go
func TestRunGrantVerifiesByKind(t *testing.T)            // a run grant with a run_ id verifies; a session grant's tty_ id under Kind run, or a run id under Kind session, is ErrGrantShape; Attach must end in RunAttachPathPrefix+id
func TestRunDoorAdmitsAFleetInstance(t *testing.T)       // apiruns: a record on fleet/home is 202 (Plan 3's fleet sentence is gone); the grant object exists at RunGrantKey; a platform-box record gets no grant
func TestBoxRunDoorNeedsTheFleetsOwnCredential(t *testing.T) // as TestBoxDoorNeedsTheFleetsOwnCredential, at /api/box/runs/{id}
func TestRelayWritesWhatTheBoxWouldHave(t *testing.T)    // a fake box sends its hello, waits for picked, sends two chunks and End{exit 0}: the record's ActiveRun moves queued -> picked -> done; runs.ChunkKey objects and result.json are byte-identical to what bucketRunSink writes for the same inputs
func TestRelayCarriesAFullSizedChunk(t *testing.T)        // finding 11: a chunk of exactly runs.ChunkBytes (262,144) bytes crosses as one frame and is stored byte for byte; a frame one byte larger, hand-built by the fake box, is refused by the door's receive (websocket.ErrFrameTooLarge) and the run ends as lost (rule 5)
func TestFleetRunsWorkerRelaysLargeOutput(t *testing.T)    // finding 11, the real runsWorker and chunker over relayRunSink: the fake launcher writes 600 KiB to spec.Stdout in one Write, which the chunker cuts into chunks of 262,144, 262,144 and 90,112 bytes in the bucket, and the CLI's poll reads all 614,400 bytes in order
func TestRunPickupUsesTheBoxBootNotTheIncarnation(t *testing.T) // finding 12: hello {Box "box-a", Boot "b00t"} on a record whose incarnation is "inc-1": ActiveRun.Box == "box-a", BootID == "b00t"; the real runsWorker's launchable passes with w.box "box-a", w.boot "b00t", and refuses with w.boot "inc-1"
func TestRelayWorkerStartsNothingBeforeThePickupAck(t *testing.T) // finding 12: a console seam delays RunPicked: the launcher's RunCmd is not called before it; RunStateNotPicked (the run was cancelled first) -> RunCmd never called, no result from the box; silence past OpenWait (shortened) -> never called, connection closed; a RunPicked naming another boot -> never called
func TestRunHelloIsChecked(t *testing.T)                   // another run's id, an empty boot, a 129-byte box: closed, no pickup CAS, the record unchanged
func TestRelayLostAfterPickupEndsTheRunAsLost(t *testing.T) // the fake box drops after RunPicked and one chunk: result.json has Interrupted InterruptedLost and LastSeq 1; ActiveRun is done under the hello's box and boot
func TestFleetRunsWorkerWritesNothingToTheBucket(t *testing.T) // a fleet runsWorker with a store failing every Put/Delete: the run completes through the relay; the CLI's poll reads the console-written output
func TestPlatformRunsWorkerIsUnchanged(t *testing.T)     // a platform box: bucketRunSink; no dial is attempted
func TestForgedRunGrantExpiresTheRun(t *testing.T)       // a grant signed by another key: no dial; the console's sweep expires the run at PickupWindow with today's result
```

- [ ] **Step 2: Run them to make sure they fail**

Run: `go test ./internal/interactive/ -run 'TestRunGrant|TestRunFrames' -count=1`, `go test ./internal/console/ -run 'TestRunDoorAdmitsAFleetInstance|TestBoxRunDoor|TestRelay|TestRunPickupUsesTheBoxBoot|TestRunHelloIsChecked|TestForgedRunGrant' -count=1`, `go test ./internal/host/ -run 'TestFleetRunsWorker|TestPlatformRunsWorker|TestRelayWorkerStartsNothing' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement** as above. Move today's runs-worker writes behind `bucketRunSink` first, with no behaviour change, and run `go test ./internal/host/ -run 'TestRuns|TestRunResult' -count=1` (PASS) before adding the relay.

- [ ] **Step 4: Census, then run**

Add `route GET /api/box/runs/{id}` to `claim-routes.txt` and a refused fixture (409, `claimInteractiveUnsupportedMsg`). The runs worker change is agent code; the console's record and `runs/` writes are new Put sites: add them to the record-write census as Plan 1 Task 3 Step 4 does, `PROPOSED-rootfs-apps-6`, and the proposal on #280. Run the Step 2 commands and `go test ./internal/console/ -run 'TestClaimConsoleRouteCensus|TestClaimConsoleMutationInvariant|TestAPIRuns|TestRunSweep' -count=1`. Expected: PASS.

- [ ] **Step 5: Docs and copy.** In `docs/site/cli.md`'s `carlos run` section, remove RFS-3-C28's sentence and write RFS-6-C62 in its place; mark RFS-3-C28 `struck` in the deck (it stays in `rootfsCopyIDs`, joins `rootfsCopyStruck`) and remove it from `rootfsCopyBuilt` (the gate's struck-row rule, Plan 1 Task 1), and add RFS-6-C62 to C64. Run `go test ./internal/docsite/ -count=1` and the series copy gate. Expected: PASS.

- [ ] **Step 6: The dev-box check** (ask Paul first: ruling R10 approved the dev fleet box for Plans 2 and 4's checks only, so using it, or any box, here needs his approval of that scope): `carlos run --app shop --instance <host> -- /rails/bin/rails runner 'puts ActiveRecord::Base.connection.tables.sort.join(" ")'` on the fleet instance prints the tables, `carlos logs` shows the run, and the box made no `runs/` write (the store door's refusal log is empty for it).

- [ ] **Step 7: Commit**

```bash
git add internal/interactive internal/console internal/host docs/site/cli.md docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md approved_rootfs_copy_test.go internal/provision
git commit -m "carlos run: reach fleet boxes over the box-dials-the-console door (rootfs plan 6, ruling R7)"
```

---

## Calls made in this plan (for review)

- The box dials the console for each session, authorized by a grant signed with the release key. No console-to-box path and no new box setting (see the spec differences above).
- A session has its own role and units, so it runs beside a run. Sessions and runs do not block each other. A session does not block a move. A move in flight refuses a new session, and the move's freeze interrupts an open one. A deploy, a restart, a hibernation or a move ends an open session with the stop's reason.
- The agent allocates the pty and hands its far end to the trampoline over the unit's stdin socket, to a root peer only. `/dev/pts` is hidden in every instance namespace, which also stops tenants opening each other's terminals, and the slave carries `TIOCEXCL`.
- The per-app setting lives in the app's default config bundle. An owner turns it on, and any member may turn it off. Both doors and the box check it.
- Idle means no keystroke for 30 minutes; output does not count. The maximum is 6 hours, and there is no `--timeout` for sessions. The hangup grace is 10 s, then the unit's stop (SIGTERM, then SIGKILL 20 s later).
- No resume after a dropped connection in v1. The Windows CLI refuses `-it`.
- `carlos console` resolves `console` from the manifest of the version the instance's channel serves, on the console. For a binary app (no `processes`) it refuses with RFS-6-C33.
- A non-interactive `carlos run` on a fleet box is carried over the same door (Task 16, ruling R7): the box dials per run, and the console makes the record and `runs/` writes the store door would refuse the box.

---

## String table

Every string is human text the plan introduces. Existing approved strings it reuses are not listed: run's not-an-instance, `runClassRefusal`, `runMovingMsg`, `runImportMsg`, `runTooManyMsg`, `runDirectModeMsg`, the argv refusals, and the activator stop reasons.

| ID | Where | Text |
|---|---|---|
| RFS-6-C01 | `run.go` usage | `carlos run --app <app> --instance <host> -it -- <arg>...` |
| RFS-6-C02 | `run.go` flag `-it`, `--interactive` | `run the command in a terminal session. what you type goes to it, and its screen comes back` |
| RFS-6-C03 | `run.go` | `-it takes no --file. a session reads from your keyboard instead` |
| RFS-6-C04 | `run.go` | `-it takes no --timeout. a session ends after 30 minutes without a keystroke, and after 6 hours at most` |
| RFS-6-C05 | `run.go` | `-it takes no --follow. a session cannot be picked up again once its connection is gone` |
| RFS-6-C06 | `interactive_cli.go` | `carlos run -it needs a terminal. run it from an interactive shell, or leave out -it to run the command without one` |
| RFS-6-C07 | `interactive_term_other.go` | `terminal sessions do not work on Windows yet. use carlos run without -it, or a macOS or Linux terminal` |
| RFS-6-C08 | `interactive_cli.go` usage | `usage: carlos console --app <app> --instance <host>` |
| RFS-6-C09 | flag `--app` | `the app whose console to open` |
| RFS-6-C10 | flag `--instance` | `the instance to open it on` |
| RFS-6-C11 | `interactive_cli.go` | `carlos console takes no command. it opens the console process the app's manifest declares. to run another command: carlos run -it --app <app> --instance <host> -- <command>` |
| RFS-6-C12 | `interactive_cli.go` | `carlos console works only through a signed-in console, and this shell is in direct bucket mode. unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR, then run carlos auth login --console <url>` |
| RFS-6-C13 | status | `%s: waiting for its box to open the session` |
| RFS-6-C14 | status | `%s: starting the session. a sleeping instance wakes first` |
| RFS-6-C15 | status | `%s: connected. the session ends when the command exits` |
| RFS-6-C16 | `interactive_cli.go` | `could not open a session connection to %s: %v` |
| RFS-6-C17 | `interactive_cli.go` | `lost the connection to %s. the box closes the session within two minutes` |
| RFS-6-C18 | `sessionExit` | `%s: no box opened the session within 60 seconds. its box may be running an older release, or may not reach the console` |
| RFS-6-C19 | `sessionExit` | `%s: the session ended after 30 minutes without a keystroke` |
| RFS-6-C20 | `sessionExit` | `%s: the session ended at its 6 hour limit` |
| RFS-6-C21 | `sessionExit` | `%s: the session was interrupted: %s` |
| RFS-6-C22 | `sessionExit` | `%s: the connection to its box dropped, so the session was closed` |
| RFS-6-C23 | `sessionExit` | `%s: the session was cancelled before it started` |
| RFS-6-C24 | `sessionExit` | `%s: the box is not on the nested layout yet, so it cannot open a session` |
| RFS-6-C25 | `sessionExit` | `%s: the box has host claims armed. it cannot open a session yet` |
| RFS-6-C26 | `sessionExit` | `%s: the instance did not wake. %s` |
| RFS-6-C27 | console door and `sessionExit` | `interactive sessions are off for %s. an owner can turn them on with carlos apps set %s --interactive on` |
| RFS-6-C28 | `sessionExit` | `%s was deleted and created again after this session was requested. the session did not start` |
| RFS-6-C29 | `sessionExit` | `%s is an import that is not committed yet. the session did not start` |
| RFS-6-C30 | `sessionExit` | `%s: its box is still closing the last session. try again in a minute` |
| RFS-6-C31 | `sessionExit` | `carlos run: the box did not open the session: %s` |
| RFS-6-C32 | console door | `%s already has an interactive session open, started by %s` |
| RFS-6-C33 | console door | `%s runs a release that declares no console process. add a console entry to processes in the app's manifest, or name the command: carlos run -it --app %s --instance %s -- <command>` |
| RFS-6-C34 | console door | `interactive sessions need this console to hold the release signing key` |
| RFS-6-C35 | console doors, host-claim | `interactive sessions are not available on this console yet. they need the host-claim launch protocol` |
| RFS-6-C36 | console door | `the session request is malformed` |
| RFS-6-C37 | console door | `could not open the session. try again` |
| RFS-6-C38 | setting door | `only an owner of the account can turn interactive sessions on` |
| RFS-6-C39 | setting door | `say whether interactive sessions are on or off` |
| RFS-6-C40 | setting door audit detail | `turned interactive sessions %s for %s (%s)` |
| RFS-6-C41 | `apps_swap.go` usage | `  --interactive on\|off    whether members may open a terminal session on the app's instances, with carlos run -it or carlos console. it is off until an owner turns it on. a session can read and change everything the instance can` |
| RFS-6-C42 | flag `--interactive` | `on or off: whether members may open terminal sessions on the app's instances` |
| RFS-6-C43 | `apps_swap.go` | `apps set: --interactive is on or off, not %q` |
| RFS-6-C44 | `apps_swap.go` | `%s: interactive sessions are on. any member can open a terminal on its instances with carlos run -it` |
| RFS-6-C45 | `apps_swap.go` | `%s: interactive sessions are off` |
| RFS-6-C46 | `apps_swap.go` | `apps set: the change did not stick (the console stored interactive %s). run it again` |
| RFS-6-C47 | `apps_swap.go:39`, replaces `appsSetNothing` | `apps set: nothing to set. Pass --swap, --swap-concurrency, --interactive or one of the update settings` |
| RFS-6-C48 | `carlos logs` | `interactive session %s opened by %s` |
| RFS-6-C49 | `carlos logs` | `interactive session %s ended with exit %d after %s` |
| RFS-6-C50 | `carlos logs` | `interactive session %s ended after %s: %s` |
| RFS-6-C51 | `carlos logs` reason | `30 minutes passed without a keystroke` |
| RFS-6-C52 | `carlos logs` reason | `it reached its 6 hour limit` |
| RFS-6-C53 | `carlos logs` reason | `the person's connection closed` |
| RFS-6-C54 | `carlos logs` reason | `the box lost its connection to the console` |
| RFS-6-C55 | `carlos logs` | `interactive session %s did not start: %s` |
| RFS-6-C56 | `carlos logs` refusal | `interactive sessions are off for this app` |
| RFS-6-C57 | `carlos logs` refusal | `the box was still closing the last session` |
| RFS-6-C58 | `cli.md`, `### carlos run` | `With -it, the command runs in a terminal session instead: what you type goes to it and its screen comes back, so a REPL or a shell works. The app must allow it first, with carlos apps set <app> --interactive on, which only an owner can do. A session ends when the command exits, after 30 minutes without a keystroke, after 6 hours, or soon after your connection drops. A deploy, a restart or a move of the instance ends it too. Ctrl-C and Ctrl-D go to the command. One session at a time per instance, beside any run. Who opened it, where, when it ended and how are in the audit log. What you type and what it prints are not kept.` |
| RFS-6-C59 | `cli.md`, `### carlos console` | `Opens the console process your app's manifest declares, in a terminal session, as carlos run -it would. carlos ship fills one in for Rails, Laravel and Django apps when the manifest has none. An app without one is refused, and the message says how to name a command instead.` |
| RFS-6-C60 | `cli.md`, `carlos apps set` | `--interactive on lets any member open a terminal session on the app's instances with carlos run -it or carlos console. A session can read and change everything the instance can, so it is off until an owner turns it on. Any member can turn it off.` |
| RFS-6-C61 | `cli.md`, exit codes | `A session exits with the command's own status, 124 when it ended for lack of keystrokes or at 6 hours, 125 when it was interrupted or its box's connection dropped, 130 when you cancelled it before it started, 3 when the box refused it or none opened it within 60 seconds, 2 when the console refused it, and 1 when carlos lost its connection to the console.` |
| RFS-6-C62 | `cli.md`, `### carlos run`, replaces RFS-3-C28 | `On a customer fleet, the instance's box reaches the console for the run itself, so carlos run works there as it does on any other box.` |
| RFS-6-C63 | `carlos logs` (box, a run grant that did not verify) | `run %s was not started on this box: its grant could not be verified` |
| RFS-6-C64 | `carlos logs` (box, the relay dropped mid-run) | `run %s lost its connection to the console, so it was stopped` |
