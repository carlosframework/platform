# Inference gateway, plan 3: the unit and box plumbing

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Run plan 1's gateway and plan 2's authority reader on one
platform box as `carlos-inference.service`, under its own user, with its
own database directory, its own replicator, a restore gate an operator
clears with `carlos inference restore confirm`, and a storage check that
proves the unit reads and writes the bucket under its real user and
environment.

**Architecture:** A new package, `internal/inferencebox`, holds everything
box-side that is not core: the environment, the vendor key file and its
watch, the restore policy over plan 1's marker and `<db>.home` sidecar
(R2), the evidence a confirmation shows, a root-only control socket, the
replica configuration, `Replicate` and `Serve`. The root package adds the
`inference` clireg node with three box-local leaves (`serve`,
`replicate`, `restore confirm`). `internal/host` gets the two units, the
user, the directories, the arming and `restartInference`. The replicator
is the box's external litestream (0.5 or later, checked at start), run by
`carlos inference replicate`, which writes a one-database config at start
and execs it.

**Tech Stack:** Go; systemd units embedded in `internal/host/units`;
litestream 0.5.15 (`/usr/local/bin/litestream`); `release.Store`;
`clireg`; OpenTofu (one lifecycle rule).

**Spec:** `docs/superpowers/specs/2026-09-21-platform-inference-design.md`,
revision 8 (approved 2026-11-30). §N below are the spec's. Plan boundary:
§18.2 item 3. **Interfaces:**
`docs/superpowers/plans/2026-11-30-inference-plans-interfaces.md`. This plan
lands on the same branch after plans 1 and 2 and merges with plan 4
(§18.2, "Order and switch-on").

## Global Constraints

- **Paths and modes (§5.1).** User `carlos-inference` (system user, own
  group, no home, nologin). `/etc/carlos-inference` 0750
  `root:carlos-inference`; the key `/etc/carlos-inference/vendor-key` 0640
  `root:carlos-inference`. `/var/lib/carlos-inference` 0700
  `carlos-inference:carlos-inference`; the database
  `/var/lib/carlos-inference/inference.db`. Neither is under `/data`.
- **Both units** run `User=carlos-inference`, `Group=carlos-inference`,
  `SupplementaryGroups=carlos` (astra R2-6),
  `ConditionPathExists=/etc/carlos-inference/vendor-key`,
  `ReadWritePaths=/var/lib/carlos-inference`, `EnvironmentFile=-/etc/carlos/host.env`.
- **`UnsetEnvironment=` is exactly** `CARLOS_SECRETS_KEY CARLOS_RELEASE_KEY
  CARLOS_TUNNEL_TOKEN CARLOS_SERVICE_TOKEN CARLOS_SIDECAR_TOKEN
  CARLOS_DNSIMPLE_TOKEN CARLOS_ALERT_WEBHOOK CARLOS_ADMIN_TOKEN
  CARLOS_INSTANCE_KEY` on both units: the mailer's `CARLOS_*` names
  (`carlos-mailer.service:32`), the store's `AWS_*` environment kept.
- **IMDS is not denied.** No `IPAddressDeny=` of IMDS, no
  `AWS_EC2_METADATA_DISABLED` (§5.1 "Bucket access").
- **The gateway unit:** `MemoryHigh=384M`, `MemoryMax=512M`,
  `OOMScoreAdjust=0`, `TimeoutStopSec=35`; SIGTERM drains for at most 30 s
  (§5.4).
- **The gate invariant (one place, plan 1's store; R2, R13):** a database
  file serves and replicates only if it is the file an operator confirmed
  on this box: its marker matches the non-replicated `<db>.home` sidecar
  and its `write_seq` is not lower than the sidecar's. Any other file, a
  new one included (`OpenOptions{NewIsPending: true}`), is restore-pending
  until `carlos inference restore confirm -accept <fingerprint>`.
- **The restore procedure (this plan's half of R13):** the one code path that puts a
  database at `DBPath` is `EnsureDatabase`, which deletes `<DBPath>.home` first. Every
  documented restore (move, disaster recovery, same-box rollback) is:
  (1) `systemctl stop carlos-inference carlos-inference-litestream`, one command; the
  replicator is ordered `Before=` the gateway, so systemd stops the gateway first (drain,
  final settlements committed) and the replicator second, and the replicator's `ExecStop=`
  (`replicate -flush`, Task 3) keeps litestream running until a fresh restore of the replica
  carries the database's marker and final `write_seq`;
  (2) `systemctl show -p Result --value carlos-inference-litestream` prints `success`
  (journal: the approved "final WAL shipped" line, given only when both match; R3 P1-1).
  Anything else: delete nothing, start
  both, fix bucket access, repeat from (1);
  (3) remove `inference.db`, `-wal`, `-shm` and `inference.db.home`, start both. **Residual
  window:** a hand restore that keeps the sidecar, of a snapshot taken within 10 s of the
  sidecar's last write before an unclean stop, is not detected (its `write_seq` is not
  lower). A clean stop rewrites the sidecar at `Close`.
- **Replica:** the deployment bucket (`CARLOS_DEPLOYMENT_BUCKET`, or
  `CARLOS_DEPLOYMENT_DIR` as a file replica), prefix `inference`, key by
  `ops.ReplicaKey`: `inference/var/lib/carlos-inference/inference.db/`.
  Snapshot policy `ops.SnapshotInterval`/`ops.SnapshotRetention`.
- **The gateway listens on `127.0.0.1:8470` only** (`inferencebox.ListenAddr`,
  unused elsewhere in the tree; the coordinator's route row names this constant, R10).
- **A gateway box is a platform box.** `serve` refuses a box whose store
  would be the fleet door (no bucket and no dir) and refuses euid 0.
- **No cloud SDK under `internal/inference/...`** (§11), transitively.
  `internal/inferencebox` is not core and may import `internal/release`
  and `internal/ops`.
- **Go rules** (AGENTS.md "Writing Go here"): ctx passed on; leaves return
  errors (`rawErr`), never `log.Fatal`; tests wait on a seam, never
  `time.Sleep`; `errors.Is`/`As`; no function over 300 lines, no file over
  3,000; owner and mode checks through a `fileOwner` helper, never
  `syscall.Stat_t` (§17); Linux-only code in `_linux.go` with an
  `_other.go` stub, so the darwin, windows and linux-arm64 shards build.
- **Verification budget, every task:** `go test` with `-run` on the touched
  packages only; `-count=1` once, plus one `-race` run where a goroutine or
  socket is involved; mutation checks only on refusal, security,
  termination and lifecycle paths, at most 10 per task; CI runs the full
  suite. Go caches stay at their defaults; scratch never goes directly
  under `/tmp` (shared RAM disk). Socket and `internal/host` tests may need
  the sandbox off and `export TMPDIR=$(mktemp -d "$TMPDIR/g.XXXX")` (or
  `~/.cache/inference-box/` if a socket path runs long), removed after.
- **Copy:** every human string (CLI usage, refusals, the confirm printout,
  the docs) is Task 0's approved text, pinned by
  `approved_inference_box_copy_test.go`. No em dashes.
- **Commits:** subject under 80 characters, a body, trailer
  `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`; stage by path.
- **No AWS from the sandbox, no production change, no switch-on.** Task 10's
  root-runner leg is run by the controller with the coordinator's go;
  dev switch-on is the coordinator's (Task 12).

## Review Focus

1. **A database nobody confirmed never serves or replicates.** A new file,
   a file restored onto another box, and a file restored onto the same box
   are all pending (plan 1's marker, sidecar and `write_seq`, R2, R13),
   including a snapshot taken after the last confirmation, bar the 10 s
   window stated above. Tests in Tasks 2 and 3; the live witness in Task 10.
2. **`serve` never creates an empty database while the replica holds
   data, and never on a failed LIST.** An empty database on a moved box
   would re-apply 90 days of credits with no spend against them. Task 3.
3. **Confirmation is root-only and binds to what was shown.** Peer uid 0 on
   the socket; `-accept` must equal the fingerprint of the facts as
   restored. Task 2.
4. **SIGTERM ends within 35 s.** Drain is bounded at 30 s and the HTTP
   shutdown shares that deadline; nothing after it can block. Task 4.
5. **Group `carlos` buys the credentials file and nothing else.** Both units
   empty `/etc/carlos` except `/etc/carlos/credentials`, and hide `/data`,
   `/run/carlos`, the control channel and the mailer; the tenant guard
   classes them as owners of their own paths. Task 6.
6. **A platform update never fails on inference.** `restartInference`
   logs and continues, on apply and rollback; every armed service carries
   a `ConditionPathExists`. Task 5.
7. **A planned stop ships the final WAL before anything is deleted.** Stop order,
   `replicate -flush`, the `Result` check (Global Constraints); Tasks 3, 5, 10 step 9.

## Decisions this plan takes (spec ambiguities)

- **D1, replicator.** §5.1's "one-database config the unit writes at
  start" is taken literally: `carlos inference replicate` renders it with
  the box-wide renderer (refactored, not copied, so the path scheme stays
  one) and execs the box's litestream. The binary's version is the box's
  (IE ran 0.3.13 on 2026-10-30, durability spec), and 0.3 and 0.5 replicas
  do not restore across versions, so `replicate` refuses what
  `ops.SnapshotPolicySupported` rejects.
- **D2, replica location.** The deployment bucket has no replica prefix on
  main, so the prefix is `inference`. That bucket is versioned with no
  general noncurrent expiry and litestream rewrites constantly (#336), so
  Task 8 adds a lifecycle rule for `inference/`.
- **D3, how a restore sets the flag.** Plan 1's `Open` sets it on a
  missing sidecar, a different marker or a lower `write_seq` (R2, R13).
  A same-box restore keeps the marker, so the supported path deletes the
  sidecar first (Task 3) and `write_seq` catches a hand restore outside
  the 10 s window. `serve` restores when the file is absent: §7.1 step 2
  happens at step 4's start.
- **D4, a new database is pending too.** `serve` opens with
  `OpenOptions{NewIsPending: true}`, so first switch-on needs one
  `restore confirm`. This catches a moved gateway started empty.
- **D5, the confirm transport.** The running gateway answers a root-only
  unix socket, so no root process writes the database (root-owned
  `-wal`/`-shm` would lock the gateway out) and the confirm needs no store
  credentials.
- **D6, the key file.** JSON, `{"v":1,"vendors":{"<adapter>":{"base_url":
  "https://...","key":"...","caps":{...}}}}`, one entry per `Alias.Vendor`; `caps` is
  required and is plan 1's `wire.Caps` encoded as JSON (R11) under R18's tags, exactly:
  `developer_role`, `prompt_cache_key`, `prompt_cache_retention`, `store_false` (bools),
  `reasoning_echo` (strings), `max_tokens_field` (string). Keys reload live; a new name, or
  a changed `base_url` or `caps`, needs a restart.
- **D7, a third box-local verb.** `replicate`, the replicator unit's entry
  point, joins §12's `serve` and `restore`.
- **D8, off-cloud scope.** A #1007 remote host's credentials file is
  scoped to its region bucket only (`bootstrap.go:400-403`), so it cannot be
  the gateway. Off-cloud here means a self-hoster whose credentials file
  grants the deployment bucket.
- **D9, `/etc/carlos`.** Group `carlos` would also expose `relay-masters`
  and the probe secret; the units empty `/etc/carlos` and bind back only
  the credentials file. This narrows §5.1 and removes nothing it uses.
- **D10, §7.1 step 1's wait.** Its signal is the marker with `write_seq`: the replicator's
  `ExecStop=` restores the replica until it holds the database's marker at or above its
  `write_seq`, else fails the unit within 30 s.

## Interfaces agreed (controller reconciliation, 2026-11-30)

Settled by R1 to R6 in `2026-11-30-inference-plans-interfaces.md`. The
new package `internal/inferencebox` is this plan's; the box-local leaves
live in the root package and call it.

**Consumes from plan 1:** `store.Open` with `OpenOptions{NewIsPending}`,
the marker, `write_seq` and `<db>.home` sidecar (R2, R13), `RestorePending`,
`RestoreFacts`, `store.Check` (requested below), `Server.RestorePending()`,
`Server.ConfirmRestore(ctx)`; `NewServer`, `Config` (with `Logf`),
`Recover` (nil while pending), `RunSweeper`, `Drain`, `CutWhere`;
`vendor.NewHTTP` with `HTTPConfig{BaseURL, Key func() string, Caps}` (R4, R11).

**Consumes from plan 2:** `Bucket` and `ErrConflict` (wired from a
`release.Store` by `NewBucket`, R1); `NewReader(cfg) (*Reader, error)`,
`ReaderConfig` (`Pub` parsed here from `CARLOS_RELEASE_PUBKEY`, R1),
`Run(ctx, cut Cutter)` (R3); `Verify`, `Key`, `Heartbeat`,
`HeartbeatKey`, `DecodeHeartbeat`.

**Owns (R2, R4):** the serve policy (`NewIsPending: true`; never an
empty database while the replica holds data or its LIST fails), the
root-only control socket, `restore confirm -accept`, replicating only a
confirmed database, the vendor-key file and its watch, and
`ListenAddr = "127.0.0.1:8470"`. No device, inode or birth-time check.

**Produces for plan 4:** the `inference` clireg node,
`Audience: clireg.Customer`, to which plan 4 appends its verbs (R4); the
`### carlos inference` heading in `docs/site/cli.md`; `ListenAddr` for
the route row; `NewBucket` for the end-to-end test's reader.

---

## File structure

| File | Responsibility |
|---|---|
| `internal/inferencebox/paths.go` (new) | Constants: paths, user, `ListenAddr`, `ReplicaPrefix` |
| `internal/inferencebox/env.go` (new) | `ReadEnv`: bucket or dir, region, endpoint, public key; refusals |
| `internal/inferencebox/keyfile.go`, `fileowner_unix.go`, `fileowner_other.go` (new) | Key file load, checks, watch |
| `internal/inferencebox/gate.go` (new) | `Confirmed`, over plan 1's marker and sidecar |
| `internal/inferencebox/evidence.go`, `control.go`, `peercred_linux.go`, `peercred_other.go` (new) | Evidence, fingerprint, the root-only socket |
| `internal/inferencebox/replica.go`, `replicate.go`, `ensure.go` (new) | Config, `Replicate`, `Flush`, `ReadWriteSeq`, `EnsureDatabase` |
| `internal/inferencebox/serve.go` (new) | `Serve`: the wiring and the drain; `NewBucket` |
| `internal/ops/litestream.go`, `ops.go` | `RenderLitestreamConfig`, `ReplicaKey`, `LitestreamVersionOutput` |
| `inference_cli.go`, `inference_box.go` (new), `commands.go` | The `inference` node; `serve`, `replicate`, `restore confirm` |
| `internal/host/units/carlos-inference.service`, `carlos-inference-litestream.service` (new) | The units |
| `internal/host/bootstrap.go`, `systemapply.go` | User, dirs, tmpfiles, sysusers, arming, `restartInference` |
| `internal/host/units_isolation_test.go`, tenant templates, `claimunit_template.go`, `internal/execsandbox/hardening.go` | Isolation tables and hides |
| `internal/managedboot/units.go` | Classification of the two units |
| `internal/inference/boundary_test.go` (new) | §11 boundary |
| `infra/modules/deployment-buckets/main.tf` + its tftest | Noncurrent expiry for `inference/` |
| `docs/site/cli.md`, `docs/site/inference.md` (new), `docs/site/nav.json` | Docs |
| `parity/parity.tsv`, `parity/cli.tsv`, `docs/parity.md` | Parity row, regenerated projection |
| `internal/host/inference_storage_rootrunner_linux_test.go` (new) | The storage integration check |

---

### Task 0: UX pass and copy review (controller, no subagent)

- [ ] **Step 1: UX pass** on the `restore confirm` printout, the one screen
  an operator decides on (§5.1): lead with the state (pending, why, this
  box's label against `gateway_box`), then the restored database's facts
  beside the newest heartbeat and the signed object's credit entries, then
  the one command to run. Check it at 80 columns with three accounts.
- [ ] **Step 2: Copy review.** Through the `copy-review` gate the
  coordinator names: the `inference` usage text, every `serve`,
  `replicate` and `restore confirm` refusal, the three `-flush` lines
  (Task 3), the four confirm outcomes (Task 2), the printout, the
  `### carlos inference` section and `docs/site/inference.md` (content list
  in Task 9). Record the approved strings in
  `docs/superpowers/notes/inference-box-copy.md`; tasks 1 to 4 and 9 use
  them verbatim.
- [ ] **Step 3: Commit** the note: `inference: approved copy for the box plumbing`.

### Task 1: Environment and the vendor key file (Opus; per-task Opus review: security gate)

**Files:** Create `internal/inferencebox/{paths,env,keyfile,fileowner_unix,fileowner_other}.go`
and `env_test.go`, `keyfile_test.go`.

**Interfaces — Produces:**

```go
const (
    UserName      = "carlos-inference"
    KeyDir        = "/etc/carlos-inference"
    KeyPath       = KeyDir + "/vendor-key"
    StateDir      = "/var/lib/carlos-inference"
    DBPath        = StateDir + "/inference.db"
    ControlSocket = "/run/carlos-inference/control.sock"
    ListenAddr    = "127.0.0.1:8470"
    ReplicaPrefix = "inference"
)
type Env struct{ Bucket, Dir, Region, Endpoint string; Pub ed25519.PublicKey }
func ReadEnv(getenv func(string) string, euid int) (Env, error)
type VendorEntry struct {
    BaseURL string     `json:"base_url"`
    Key     string     `json:"key"`
    Caps    *wire.Caps `json:"caps"` // R11; a pointer so an absent "caps" is detectable
}
type KeyFile struct{ /* path, mu, entries, fi */ }
func LoadKeyFile(path string) (*KeyFile, error)
func (k *KeyFile) Names() []string                 // sorted adapter names
func (k *KeyFile) BaseURL(name string) string
func (k *KeyFile) Caps(name string) wire.Caps      // as loaded at start; never reloaded
func (k *KeyFile) Key(name string) func() string   // getter for plan 1's adapter
func (k *KeyFile) Watch(ctx context.Context, tick <-chan time.Time, logf func(string, ...any))
```

`ReadEnv`: bucket from `CARLOS_DEPLOYMENT_BUCKET`, else dir from
`CARLOS_DEPLOYMENT_DIR` (the bucket wins, as `openDeployStoreEnv` does,
`internal/host/agent.go:5782`); neither is the platform-box refusal (with
`CARLOS_FLEET` set, the approved line says a fleet box cannot run the
gateway). Region `CARLOS_DEPLOYMENT_REGION`, else `AWS_REGION`. Endpoint
`s3compat.Endpoint()`. Public key: `CARLOS_RELEASE_PUBKEY` through
`release.ParsePublicKey` (R1). `euid == 0`
refuses: root-owned `-wal`/`-shm` files would lock the gateway out.

`LoadKeyFile`, after `mailer.OpenKeyFile`'s shape (`internal/mailer/keys.go:130`): at most
64 KiB; `DisallowUnknownFields`; `v == 1`; at least one vendor; each name `[a-z0-9-]{1,32}`,
a non-empty key, a present `caps` object (`DisallowUnknownFields` reaches inside it; a value
plan 1's `NewHTTP` refuses fails `Serve`, naming the adapter), a `base_url` that is
`https://`, or `http://` to a loopback address only (the Task 10 fake); owner uid 0, group
`carlos-inference`, mode exactly 0640 (`fileOwner`, as the mailer's `keys_unix.go`). No
error string and no `%v` of a `KeyFile` contains a key byte. `Watch` re-reads when mtime,
size or inode changes (the mailer's `Changed`); a bad file keeps the loaded keys and logs
one `ALERT:` line per change, naming the check that failed; a new or removed name, or a
changed `base_url` or `caps`, is logged as "restart to apply" and ignored.

- [ ] **Step 1: Failing tests.** `TestReadEnv` (bucket; dir; both, bucket wins; neither;
  neither with `CARLOS_FLEET`; no public key; euid 0; each refusal is the approved line).
  `TestKeyFileRefuses` (one case each: world-readable, group-writable, owner not root and
  group not `carlos-inference` through a `fileOwner` seam, unknown field, `v: 2`, empty key,
  `http://` to a public host, 64 KiB + 1, no vendors, `caps` absent, an unknown field inside
  `caps`). `TestKeyFileNeverPrintsKey`. `TestKeyFileCapsRoundTrip` (a non-zero `wire.Caps`,
  every field set, written as `caps`: `Caps(name)` returns it deep-equal).
  `TestKeyFileLiteralFixture` (P2-3): `testdata/vendor-key.json`, a literal file whose
  `caps` uses R18's six names with non-zero values, loads and `Caps(name)` equals a Go
  literal; the same text with `developer_role` spelled `DeveloperRole` is refused as an
  unknown field. `TestKeyFileWatchReloads` (a fake tick channel; after a rewrite the getter
  returns the new key; after a bad rewrite it still returns the old one and one `ALERT:`
  line was logged; after a rewrite changing only `caps`, `Caps(name)` is unchanged and one
  "restart to apply" line was logged).
- [ ] **Step 2: Run** `go test ./internal/inferencebox -run 'ReadEnv|KeyFile' -count=1`: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same, then `go test -race ./internal/inferencebox -run 'KeyFileWatch' -count=1`: PASS.
  Mutation checks (6): accept mode 0644; skip the group check; accept
  `http://` to any host; keep a bad reload; print the key in an error;
  accept an absent `caps` as the zero value.
- [ ] **Step 5: Commit** `inferencebox: the environment and the vendor key file`.

### Task 2: The restore gate, its evidence and the confirm (Opus; per-task Astra review: security gate, production storage)

**Files:** Create `internal/inferencebox/{gate,evidence,control,peercred_linux,peercred_other}.go`
and tests; `inference_box.go` (the `restore confirm` leaf) and
`inference_box_test.go`.

**Interfaces — Consumes:** plan 1's `store.Open`, `OpenOptions`,
`store.Check`, `RestoreFacts`, `RestorePending`, and `Server.RestorePending`,
`Server.ConfirmRestore` (R2); plan 2's `Verify`, `Key`, `HeartbeatKey`,
`DecodeHeartbeat`, `Heartbeat`. **Produces:**

```go
// Confirmed: false if the db is absent (never created); else !pending from plan 1's
// store.Check, which applies Open's three rules read-only and writes neither the
// flag nor the sidecar (R13; requested below). Never store.Open: a second
// process's Close would rewrite the gateway's sidecar with its own write_seq.
func Confirmed(ctx context.Context, path string) (bool, error) // the replicator's gate

type HeartbeatRead struct{ Body *authority.Heartbeat; Err string }
type Evidence struct {
    Reason      string // approved copy: new database, restored from the replica, file changed
    Restored    store.RestoreFacts
    Fingerprint string // first 16 hex of sha256 over Restored's canonical JSON
    Object      *authority.Object; ObjectErr string
    BoxLabel    string
    Heartbeats  map[string]HeartbeatRead // gateway_box's and this box's
    CapturedAt  time.Time
}
type Getter interface{ Get(ctx context.Context, key string) ([]byte, string, error) }
func CaptureEvidence(ctx context.Context, st *store.Store, g Getter, pub ed25519.PublicKey,
    box, reason string, now time.Time) (*Evidence, error)

type RestoreGate interface{ RestorePending() bool; ConfirmRestore(ctx context.Context) error }
type Control struct{ /* ev *Evidence (nil when not pending), gate, durable, dir, now, peerUID seam */ }
// durable is func(ctx) { return Confirmed(ctx, DBPath) }: the store's flag, read-only
func NewControl(ev *Evidence, gate RestoreGate, durable func(context.Context) (bool, error),
    dir string, now func() time.Time) *Control
func (c *Control) Serve(ctx context.Context, ln net.Listener) error
```

Control protocol (HTTP over the unix socket): `GET /restore` returns
`{"pending":bool,"evidence":Evidence}`; `POST /restore/confirm` `{"fingerprint":"..."}`.
Every request first checks `SO_PEERCRED` uid 0, else 403 and nothing read. "Pending" in
every response is `!durable`, the store's flag, never the server's readiness. Confirm: not
pending is 409; a fingerprint other than the evidence's is 409; then
`gate.ConfirmRestore(ctx)`, which is plan 1's `Server.ConfirmRestore`:
`store.ConfirmRestore` (flag cleared and sidecar rewritten at once, so the replicator's
`Confirmed` turns true with it), **then** recovery. On nil: 200 `{"confirmed":true}`. On an
error, `durable` is read again: confirmed is 200 `{"confirmed":true,"recovery_error":"..."}`
(the store confirmed and replication is permitted; plan 1's sweeper retries the recovery
every 30 s); still pending is 503 `{"confirmed":false,"error":"..."}`; a `durable` error is
503 `{"state":"unknown","error":"..."}`. The CLI prints the approved line for each and exits
non-zero on all but the first.

`CaptureEvidence` runs once at `serve` start, after the box label has resolved and validated
(R12) and before `Recover` and the reader start (Task 4), so neither a restart settlement
nor this box's own first heartbeat changes what the operator judges, and `box` is never
empty. It refuses `box == ""` or `!authority.ValidBoxLabel(box)`. It reads `authority.Key`
and verifies it (an unverifiable or expired object is shown as `ObjectErr`, never fatal),
then the heartbeat of the object's `gateway_box` and of this box's label.

`carlos inference restore confirm [-accept <fingerprint>]` (root): dials
`ControlSocket`; with no flag it prints the approved layout (Task 0) and
the exact `-accept` line; with `-accept` it posts and prints the result.
The socket absent or refused is the approved "start carlos-inference.service,
then run this again" error. Not root is an error before dialing.

- [ ] **Step 1: Failing tests (gate).** `TestConfirmed` in a temp dir: no db, false and no
  file created; a db opened with `NewIsPending`, false; after plan 1's `ConfirmRestore`,
  true; true after writes through SQLite (open, write, close); a copy of the pre-confirm
  file renamed over it, false; the sidecar's bytes and mtime unchanged by every `Confirmed`
  call. `TestPostConfirmSnapshotIsPending` (plan 1's real store): open new, confirm,
  `ApplyCredit` A, snapshot S by `VACUUM INTO` from a second connection, `ApplyCredit` B,
  `Close`; rename S over the database, drop `-wal`/`-shm`, **keep `.home`**: `Confirmed`
  false, `store.Open` pending, `RestoreFacts` lacking B.
  `TestSnapshotInsideTheWindowIsNotDetected` pins the residual: confirm, A, `Close`; save
  `.home` and a copy S; reopen, B, `Close`; put both back (a sidecar that lagged before a
  SIGKILL): `Confirmed` true.
- [ ] **Step 2: Failing tests (control and evidence).** `TestControlRefusesNonRoot` (peer
  uid 1000: 403, gate untouched); `TestConfirmBindsToTheFingerprint` (wrong: 409, still
  pending; right: `ConfirmRestore` once, on a recording fake);
  `TestConfirmFailureStaysPending` (plan 1's real store opened pending; a gate that fails
  before any write: 503 `confirmed:false`, `Confirmed` false);
  `TestConfirmRecoveryFailsAfterDurableConfirm` (P2-4; the real store opened `NewIsPending`;
  the gate's `ConfirmRestore` runs `st.ConfirmRestore(ctx)` and then returns `errRecover`,
  standing in for `Server.ConfirmRestore`'s recovery step: 200, `confirmed:true`,
  `recovery_error` set, `Confirmed(ctx, path)` true, a second confirm 409);
  `TestConfirmDurableUnknown` (`durable` errors after a failed confirm: 503
  `state:unknown`); `TestConfirmWhenNotPending` (409); `TestEvidenceShowsBadObject` (wrong
  key: `ObjectErr` set, heartbeats still read); `TestEvidenceFingerprintStable` (same facts,
  same fingerprint; one credit id more, another). In the root package:
  `TestRestoreConfirmPrints` (fake socket; the approved text exactly),
  `TestRestoreConfirmAccept`, `TestRestoreConfirmRecoveryFailed` (the approved "confirmed;
  recovery retries" line, exit non-zero), `TestRestoreConfirmGatewayDown`,
  `TestRestoreConfirmRefusesNonRoot`; `approved_inference_box_copy_test.go`.
- [ ] **Step 3: Run** `go test ./internal/inferencebox -run 'Confirm|Control|Evidence' -count=1`
  and `go test . -run 'RestoreConfirm|ApprovedInferenceBox' -count=1`: FAIL.
- [ ] **Step 4: Implement.**
- [ ] **Step 5: Run** the same, then `go test -race ./internal/inferencebox -run 'Control' -count=1`;
  `GOOS=darwin go build ./internal/inferencebox && GOOS=windows go build ./internal/inferencebox`: PASS.
  Mutation checks (6): treat an absent database as confirmed; report
  confirmed when `Check` errors; drop the peer check; accept any
  fingerprint; `Confirmed` through `store.Open`/`Close` instead of `Check`;
  answer 503 on any `ConfirmRestore` error without re-reading `durable`.
- [ ] **Step 6: Commit** `inferencebox: the restore gate and a root-only confirm`.

### Task 3: Replica config, the replicator and restore on start (Opus; per-task Astra review: production storage)

**Files:** Modify `internal/ops/litestream.go` (`LitestreamConfig` at `:117`,
`replicaKey` at `:167`, `litestreamVersionOutput` at `:101`),
`internal/ops/ops.go` (`:181`, `:216`), `internal/ops/litestream_test.go`.
Create `internal/inferencebox/{replica,replicate,ensure}.go` and tests.

**Interfaces — Produces:**

```go
// ops
type ReplicaTarget struct{ Bucket, Prefix, Region, Endpoint, FileRoot string }
func RenderLitestreamConfig(dbPaths []string, t ReplicaTarget) string
func ReplicaKey(dbPath string) string                // was replicaKey
func LitestreamVersionOutput(bin string) string      // was litestreamVersionOutput
// LitestreamConfig(dbs, b, p, r) == RenderLitestreamConfig(dbs, ReplicaTarget{Bucket: b, Prefix: p, Region: r}), byte for byte

// inferencebox
const LitestreamBin = "/usr/local/bin/litestream"
func ReplicaConfig(env Env) string    // RenderLitestreamConfig([]string{DBPath}, target(env))
func ReplicaObjectPrefix() string     // ReplicaPrefix + "/" + ops.ReplicaKey(DBPath) + "/"
type ReplicateDeps struct {
    Getenv    func(string) string; Euid int
    Version   func(bin string) string
    Confirmed func() (bool, error)
    Tick      <-chan time.Time            // 10 s in production
    RuntimeDir string                     // $RUNTIME_DIRECTORY
    Exec      func(argv0 string, argv, envv []string) error // syscall.Exec in production
    Logf      func(string, ...any)
}
func Replicate(ctx context.Context, d ReplicateDeps) error
// ReadWriteSeq opens file:<path>?mode=ro (as store.Check) and reads plan 1's meta.home
// and meta.write_seq in one read transaction (R3 P1-1).
func ReadWriteSeq(ctx context.Context, path string) (marker string, seq uint64, err error)
type FlushDeps struct {
    Getenv    func(string) string; Euid int
    Confirmed func() (bool, error)
    WriteSeq  func(ctx context.Context, path string) (string, uint64, error) // ReadWriteSeq
    Run       func(ctx context.Context, argv []string) ([]byte, error)
    Tick      <-chan time.Time            // 2 s in production
    Tries     int                         // 12
    RuntimeDir string
    Logf      func(string, ...any)
}
func Flush(ctx context.Context, d FlushDeps) error // the replicator unit's ExecStop
type EnsureDeps struct {
    List  func(ctx context.Context, prefix string) ([]string, error) // the deploy store's
    Run   func(ctx context.Context, argv []string) ([]byte, error)
    Check func(path string) error        // ops.CheckRestoredDB
    Remove func(path string) error       // os.Remove; ErrNotExist is success
    TempDir string                       // the unit's PrivateTmp
}
func EnsureDatabase(ctx context.Context, d EnsureDeps, env Env) (reason string, err error)
```

`RenderLitestreamConfig` adds, under a replica, `endpoint:` and `force-path-style: true`
when `Endpoint` is set, and renders `url: file://<FileRoot>/<Prefix>/<key>` when `FileRoot`
is set (a `CARLOS_DEPLOYMENT_DIR` deployment). Check both spellings against `litestream`
0.5.15's config reference before coding; the dev-box check (Task 10) exercises the endpoint
form on MinIO.

`Replicate`: refuse euid 0; wait on `Tick` until `Confirmed` is true, logging one approved
"waiting for carlos inference restore confirm" line (ctx cancelled while waiting returns
nil, nothing exec'd); refuse a `Version` output `ops.SnapshotPolicySupported` rejects,
naming 0.5.15; write `ReplicaConfig` 0600 to `<RuntimeDir>/litestream.yml`; `Exec`
`litestream replicate -config <file>` with the current environment. litestream then owns the
process; systemd supervises it.

`Flush` (`replicate -flush`, D10), run by systemd as the replicator's `ExecStop=` while
litestream still runs: `ReadEnv` (so euid 0 refuses); `Confirmed` false returns nil with the
approved "nothing to ship" line (a pending or absent database never replicated). Otherwise
`marker, local := WriteSeq(DBPath)`, taken together; write `ReplicaConfig` 0600 to
`<RuntimeDir>/flush.yml`; up to
`Tries` times, one `Tick` apart, until ctx is done: `Run` `litestream restore -config
<flush.yml> -o <StateDir>/.flush-<rand>.db <DBPath>`, `WriteSeq` the copy, remove its `.db`,
`-wal`, `-shm`; a copy whose marker equals `marker` and whose `write_seq` is at or above
`local` logs the approved "final WAL shipped: write_seq N" and returns nil. A copy with
another marker is another history (an older one confirmed over, say) and never counts,
whatever its `write_seq` (R3 P1-1). After the last try it returns the approved "replica
behind: local N (marker X), replica M (marker Y)" (or the last `Run` error), the leaf
exits 1, and the unit's `Result` is not
`success`. With the gateway stopped first (Task 5's order), `local` is the final
`write_seq`, settlements committed during the drain included.

`EnsureDatabase`: the database present is a no-op with reason `""` and no LIST. Absent:
first `Remove` `<DBPath>.home`, `-wal` and `-shm` and fsync `StateDir` (any error but absent
returns before the LIST): R13, since the confirmed file's sidecar would match a snapshot of
that same file. Then `List(ReplicaObjectPrefix())`; an error returns it (never create); no
keys returns reason "new database" (`store.Open` creates); keys present: write the config to
`TempDir`, run `litestream restore -config <cfg> -o <StateDir>/.restore-<rand>.db <DBPath>`
(litestream wants an absent output, as `internal/hostbox/restore.go:111` notes), `Check`,
chmod 0600, rename onto `DBPath`, return "restored from the replica". Any failure removes
exactly the temp names it made (`.db`, `-wal`, `-shm`).

- [ ] **Step 1: Failing tests (ops).** `TestRenderMatchesLitestreamConfig`
  (four inputs, byte-identical); `TestRenderEndpoint`; `TestRenderFileRoot`;
  `TestReplicaKeyUnchanged` (`/data/registry.db` is `data/registry.db`).
- [ ] **Step 2: Failing tests (inferencebox).** `TestReplicaConfigBucket` and
  `TestReplicaConfigDir` (exact text); `TestReplicaPrefixMatchesConfig` (the LIST prefix is
  the key the config's url names); `TestReplicateWaitsForConfirm` (false, false, true: one
  exec, after the third tick; one log line); `TestReplicateCancelWhileWaiting`;
  `TestReplicateRefusesOldLitestream` (`litestream v0.3.13`: error, no exec, no file);
  `TestReplicateRefusesRoot`; `TestEnsureNeverCreatesOnListError`;
  `TestEnsureEmptyReplicaIsNew`; `TestEnsureRestoresAndChecks` (fake `Run` writes a SQLite
  file; `DBPath` exists 0600 after); `TestEnsureCheckFails` (no `DBPath`, no temp names
  left); `TestEnsurePresentIsNoop` (no `List`, `.home` untouched).
  `TestEnsureDeletesTheSidecarBeforeRestoring` (plan 1's real store): confirm, `ApplyCredit`
  A, `Close`; copy the database aside as the replica; remove only `inference.db`; the fake
  `Run` fails the test if `.home` exists, then writes the copy. After `Ensure`, `.home` is
  absent and `store.Open` is pending (with `.home` kept, marker and `write_seq` would
  match). `TestEnsureSidecarRemoveErrorStops` (`Remove` returns `EACCES`: error, no `List`,
  no `Run`). `TestReadWriteSeqMatchesSidecar` (plan 1's real store: confirm, three
  `ApplyCredit`s, `Close`; `ReadWriteSeq` equals the sidecar's `marker` and `seq`).
  `TestFlushWaitsForTheFinalSeq` (real store at seq N; the fake `Run` writes copies at N-2,
  N-1, N: nil after the third try, one "shipped" line, no `.flush-*` name left);
  `TestFlushReplicaBehind` (stays N-1, `Tries` 3: the approved error naming both);
  `TestFlushNothingToShip` (`Confirmed` false: nil, no `Run`); `TestFlushRefusesRoot`.
  `TestFlushRefusesAnotherHistory` (R3 P1-1, the finding's case; plan 1's real store):
  confirm, commit to seq 40 and copy the file aside, commit on to `write_seq` 100, `Close`,
  keep that copy as the bucket's replica; put back the seq-40 copy with `.home` removed,
  `ConfirmRestore` (the marker rotates), commit through seq 60, `Close`. A fake `Run` writing the seq-100 copy every try, `Tries`
  3: the "replica behind" error naming both markers, no "shipped" line. A `Run` writing a
  copy of the current database (new marker, seq 60): nil.
- [ ] **Step 3: Run** `go test ./internal/ops -run 'Render|ReplicaKey|LitestreamConfig' -count=1`
  and `go test ./internal/inferencebox -run 'Replica|Replicate|Ensure|WriteSeq|Flush' -count=1`: FAIL.
- [ ] **Step 4: Implement;** `ops.go` calls the renamed functions.
- [ ] **Step 5: Run** the same: PASS. Mutation checks (10): create on a LIST error; skip
  `Check`; exec before confirmed; invert the version gate; rename before `Check`; skip the
  sidecar removal; remove it after `Run` instead of before; `Flush` accepting a copy below
  `local`; `Flush` returning nil after the last try; `Flush` comparing `write_seq` alone.
- [ ] **Step 6: Commit** `inferencebox: replicate inference.db and restore it on start`.

### Task 4: `serve`, `replicate` and the `inference` node (Opus; per-task Astra review: termination)

**Files:** Create `internal/inferencebox/serve.go`, `serve_test.go`,
`inference_cli.go`; modify `inference_box.go`, `commands.go` (beside
`mailerCommand()` at `:158`), `parity/parity.tsv` (after `mailer-serve`,
`:256`), then `make parity-doc` (`parity/cli.tsv`, `docs/parity.md`).

**Interfaces — Consumes:** plan 1's `store.Open` with `OpenOptions`,
`inference.NewServer`, `Config` (with `Logf`), `Server` methods,
`vendor.NewHTTP` with `HTTPConfig{BaseURL, Key, Caps}` (R4, R11); plan 2's
`authority.NewReader`, `ReaderConfig`, `Bucket`, `ErrConflict`,
`(*Reader).Run(ctx, cut)` (R1, R3);
`host.OpenDeployStore` (`internal/host/agent.go:5769`), `host.BoxLabel`
(`internal/host/metrics_loop.go:899`). **Produces:**

```go
type Gateway interface {
    Handler() http.Handler
    Recover(ctx context.Context) error
    RunSweeper(ctx context.Context)
    Drain(ctx context.Context)
    authority.Cutter // CutWhere: the reader's Run takes the gateway (R3)
    RestoreGate
}
type AuthorityReader interface{ inference.Authority; Run(ctx context.Context, cut authority.Cutter) }
// NewBucket adapts the deploy store to plan 2's Bucket (R1): GetIfChanged via release.ConditionalGetter,
// else (absent or ErrUnsupported) Get with an ETag compare; release.ErrCASConflict wraps authority.ErrConflict.
func NewBucket(st release.Store) authority.Bucket
type ServeDeps struct {
    Getenv      func(string) string; Euid int
    Now         func() time.Time; Logf func(string, ...any)
    OpenStore   func(ctx context.Context, path string, opt store.OpenOptions) (*store.Store, error)
    DeployStore func(ctx context.Context) (release.Store, error)
    BoxLabel    func() string
    NewVendor   func(vendor.HTTPConfig) (vendor.Vendor, error) // vendor.NewHTTP
    NewGateway  func(inference.Config) (Gateway, error)
    NewReader   func(authority.ReaderConfig) (AuthorityReader, error) // authority.NewReader
    Ensure      func(ctx context.Context, env Env) (string, error)
    Listen      func(network, addr string) (net.Listener, error)
    KeyTick, ReplicaTick <-chan time.Time
    DrainFor    time.Duration // 30 s
}
func Serve(ctx context.Context, d ServeDeps) error
```

`Serve`, in this order: `ReadEnv`; `LoadKeyFile` and one adapter per name, each
`NewVendor(vendor.HTTPConfig{BaseURL: k.BaseURL(n), Key: k.Key(n), Caps: k.Caps(n)})` (R11);
`BoxLabel`, retried with backoff until it is non-empty and passes `authority.ValidBoxLabel`,
logging while it waits and never starting with an empty label (R12); `Ensure` (reason);
`OpenStore(DBPath, OpenOptions{NewIsPending: true})` (plan 1 sets the flag on a new,
unmatched or rolled-back file, R2, R13); if the store says pending, `CaptureEvidence` with
that label and Ensure's reason, or "file changed"; `NewReader` with
`NewBucket(DeployStore)`, the same label and `ReadEnv`'s key; `NewGateway` with the reader
as `Authority`; `Recover`; then `go reader.Run(ctx, gateway)` (R3), `go RunSweeper`, `go
keyFile.Watch`; listen on `ControlSocket` (always, so confirm can say "nothing to confirm")
and on `ListenAddr` with `http.Server{ReadHeaderTimeout: 10s, IdleTimeout: 120s}` and no
write timeout (streams). On ctx done: one `drainCtx` of `DrainFor`; `Drain` and
`httpServer.Shutdown` both take it, concurrently; then cancel the background goroutines,
close the store, return nil. A listen failure or a `Recover` error returns the error (the
unit restarts).

Leaves, all `rawErr`, all box-local, `skipGolden` with the mailer's reason for the two
daemons: `serve` calls `Serve` under `signal.NotifyContext(SIGTERM, SIGINT)`; `replicate`
calls `Replicate` with `syscall.Exec` under the same, and `replicate -flush` calls `Flush`
(`Tries` 12, a 2 s ticker, a ctx deadline of 30 s, inside the unit's `TimeoutStopSec=35` for
`ExecStop=`; exit 1 on its error); `restore confirm` (Task 2) sits under a `restore` branch.
`Serve` passes `NewControl` a `durable` of `Confirmed(ctx, DBPath)`. `inferenceCommand()`
has `Audience: clireg.Customer` and the approved usage text; plan 4 appends its children.
Parity row:

    inference-box	box	box-local	inference serve ; inference replicate ; inference restore confirm				Runs the inference gateway and its replicator, or confirms a restored database.

- [ ] **Step 1: Failing tests** (fakes for `Gateway` and the reader; plan 1's real store in
  a temp dir; `release.DirStore` as the deploy store): `TestServeOrder` (the call log above;
  the label resolved before `Ensure` and evidence, evidence before `Recover`, `Recover`
  before `Run`); `TestServeWaitsForBoxLabel` (a new database; `BoxLabel` returns "", then an
  invalid label, then `box-a1`; the deploy store's object names `gateway_box` `box-old`: a
  log line while waiting; `Evidence.BoxLabel` and `NewReader`'s label are `box-a1`; the keys
  read before it are exactly `authority.Key`, `HeartbeatKey("box-old")` and
  `HeartbeatKey("box-a1")`; a cancelled ctx while waiting returns without starting);
  `TestServeBuildsAdaptersWithKeyFileCaps` (two adapters, distinct non-zero `caps`, the real
  `vendor.NewHTTP` behind a recording `NewVendor`: each `HTTPConfig.Caps` and each
  `inference.Config.Vendors[name].Caps()` deep-equals its entry);
  `TestServePendsAnUnconfirmedDatabase` (new file: pending with "new database"; a confirmed
  one: not set, no evidence); `TestServeDrainBounded` (cancel; `Drain` and `Shutdown` see
  one deadline `DrainFor` after the cancel; a `Drain` that ignores ctx is abandoned at the
  deadline and `Serve` returns; store closed last); `TestServeListensOnLoopbackOnly`;
  `TestServeRefusesWithoutKeyFile`; `TestServeRecoverErrorReturns`; `TestBucketAdapter` (a
  `DirStore`; a store with no `GetIfChanged` and a prefix store over it fall back to `Get`,
  an equal ETag unchanged; a lost CAS is `authority.ErrConflict`; moved from plan 2, R1).
  Root package: `TestInferenceNodeAudiences` (`serve`, `replicate`, `restore confirm`
  box-local; parent customer), then the projection and parity tests.
- [ ] **Step 2: Run** `go test ./internal/inferencebox -run 'Serve|BucketAdapter' -count=1`: FAIL.
- [ ] **Step 3: Implement;** add the row; `make parity-doc`.
- [ ] **Step 4: Run** the same, `go test -race ./internal/inferencebox -run 'Serve' -count=1`,
  `go test . ./internal/parity -run 'Inference|CLIProjection|Parity|Golden' -count=1`,
  and the three cross builds of `.`: PASS. Mutation checks (7): drain with
  no deadline; listen on `:8470`; open without `NewIsPending`; capture evidence
  after `Recover`; `Shutdown` before `Drain` starts; capture evidence
  before the label resolves (with the first `BoxLabel` result); build an
  adapter without `Caps`.
- [ ] **Step 5: Commit** `cli: carlos inference serve, replicate and restore confirm`.

### Task 5: Units, user, directories and the apply (Opus; per-task Astra review: root, termination)

**Files:** Create `internal/host/units/carlos-inference.service`,
`internal/host/units/carlos-inference-litestream.service`,
`internal/host/inference_units_test.go`. Modify `internal/host/bootstrap.go`
(`tmpfilesConf` `:72`, `sysusersConf` `:137`, `enabledUnits` `:196`,
`armedUnits` `:262`, `dirs` `:498`, `privilegedPlan` `:793`),
`internal/host/systemapply.go` (`:51`, `:839`, `:1862`, `:2144`),
`systemapply_test.go`, `group_maintenance_test.go` (`:695`),
`internal/managedboot/units.go`.

`carlos-inference.service` (comments explain each choice, as the mailer's
header does; they are free):

```ini
[Unit]
Description=carlos inference gateway
After=network-online.target
Wants=network-online.target
ConditionPathExists=/etc/carlos-inference/vendor-key

[Service]
EnvironmentFile=-/etc/carlos/host.env
UnsetEnvironment=CARLOS_SECRETS_KEY CARLOS_RELEASE_KEY CARLOS_TUNNEL_TOKEN CARLOS_SERVICE_TOKEN CARLOS_SIDECAR_TOKEN CARLOS_DNSIMPLE_TOKEN CARLOS_ALERT_WEBHOOK CARLOS_ADMIN_TOKEN CARLOS_INSTANCE_KEY
ExecStart=/opt/carlos/carlos inference serve
Restart=always
RestartSec=5
TimeoutStopSec=35
User=carlos-inference
Group=carlos-inference
SupplementaryGroups=carlos
RuntimeDirectory=carlos-inference
RuntimeDirectoryMode=0700
ReadWritePaths=/var/lib/carlos-inference
TemporaryFileSystem=/etc/carlos:ro
BindReadOnlyPaths=-/etc/carlos/credentials
InaccessiblePaths=-/data -/run/carlos -/run/carlos-control -/run/carlos-mailer -/etc/carlos-mailer
# NoNewPrivileges=yes through SystemCallArchitectures=native: the mailer's
# block, carlos-mailer.service:44-64, verbatim (ProtectSystem=strict,
# PrivateTmp=yes, RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX,
# MemoryDenyWriteExecute=yes, SystemCallFilter=@system-service, ...).
Environment=GOMEMLIMIT=352MiB
MemoryHigh=384M
MemoryMax=512M
OOMScoreAdjust=0

[Install]
WantedBy=multi-user.target
```

`carlos-inference-litestream.service` is the same `[Unit]` with `Description=carlos
inference replicator (inference.db to the deployment bucket)`, `After=network-online.target`
and **`Before=carlos-inference.service`** (P1-1: systemd stops units in the reverse of their
start order, so one `systemctl stop` of both stops the gateway first and the replicator only
after the gateway has exited; at start the replicator only waits on `Confirmed`), and the
same `[Service]` except: `ExecStart=/opt/carlos/carlos inference replicate`;
`ExecStop=/opt/carlos/carlos inference replicate -flush` (D10; systemd runs it before
SIGTERM reaches litestream, and a non-zero exit sets the unit's `Result`);
`Environment=LOG_LEVEL=warn` (#802, as `carlos-litestream.service:23`);
`RuntimeDirectory=carlos-inference-litestream`; `InaccessiblePaths=` also names
`-/etc/carlos-inference -/run/carlos-inference` (the replicator needs neither the key nor
the control socket; Task 6's guard requires both); `Restart=always`, `RestartSec=2`,
`RestartSteps=5`, `RestartMaxDelaySec=60` (the box-wide replicator's back-off);
`TimeoutStopSec=35` (systemd applies it to `ExecStop=`, whose own deadline is 30 s, and
again to litestream's 30 s shutdown sync, `third_party/litestream/db.go:36`); `MemoryMax=256M`, `Environment=GOMEMLIMIT=192MiB`; no
`MemoryHigh`, `OOMScoreAdjust` stays at its default.

Bootstrap (spelled once, as `relayUnitName` is):

- `const inferenceUser = "carlos-inference"`, `inferenceUnitName`,
  `inferenceReplicatorUnitName`.
- `sysusersConf` gains `u carlos-inference - "CARLOS inference gateway" - /usr/sbin/nologin`
  before any tmpfiles line names its group (the mailer's comment, `:132-136`).
- `tmpfilesConf` gains `d /etc/carlos-inference 0750 root carlos-inference -`
  and `d /var/lib/carlos-inference 0700 carlos-inference carlos-inference -`
  beside the mailer's lines (`:120-121`); `d` re-asserts mode and owner on
  every boot and every apply, which is "the tmpfiles entry keeps its
  ownership" (§5.1).
- `dirs` gains both (0750, 0700) so a staging root has them;
  `privilegedPlan` gains the `useradd` after the mailer's (`:796`).
- `enabledUnits` gains both units. `armedUnits` starts a service only from
  a named set, `conditionArmed = {relayUnitName, inferenceUnitName,
  inferenceReplicatorUnitName}`, replacing the single `u == relayUnitName`.

Apply: `systemInferenceUnit = "carlos-inference"`, `systemInferenceReplicatorUnit =
"carlos-inference-litestream"`; `restartInference()` mirrors `restartRelay` (`:1862-1870`):
group maintenance check, then for the gateway and then the replicator, `reset-failed` and
`restart`, each error logged and swallowed. Called after `restartRelay()` at `:839` and
`:2144`. Its doc comment says why `restart` and not `try-restart` (the relay's reason) and
that the gateway's stop can take up to 35 s of the apply (§5.4) and the replicator's
`-flush` up to 30 s more.

Managed boxes: the two units are not maintenance units, so a managed box
gates them until admission (`internal/managedboot/units.go:58`); add them
wherever `TestManagedUnitClassification` requires every embedded unit to be
classed.

- [ ] **Step 1: Failing tests** (`inference_units_test.go`, reading the embedded units as
  the mailer's tests do, `units_isolation_test.go:954`): `TestInferenceUnitShape` (each
  directive above, exact, for both units, and the mailer's hardening block line for line;
  `UnsetEnvironment` equal to the constraint's list as a set; no `AWS_` on it; no
  `IPAddressDeny`; no `AWS_EC2_METADATA_DISABLED`); `TestInferenceUnsetCoversMailerSecrets`
  (every `CARLOS_*` name on the mailer's line is on both);
  `TestArmedServicesCarryACondition` (every `.service` `armedUnits(enabledUnits)` returns
  has a `ConditionPathExists=` line: the guard for the whole set);
  `TestEnabledUnitsArmInference`; `TestTmpfilesInferenceLines` (exact lines; the sysusers
  `u` line precedes the tmpfiles group use); `TestPrivilegedPlanAddsInferenceUser`;
  `TestBootstrapStagesInferenceDirs` (`-root` temp: both dirs, modes). In
  `systemapply_test.go`: `TestApplyRestartsInference` (call log: edge, relay, gateway,
  replicator; `reset-failed` before each `restart`);
  `TestApplyInferenceRestartFailureDoesNotFailTheUpdate`;
  `TestApplyRollbackRestartsInference`. `TestInferenceStopOrder` (P1-1): the replicator's
  `[Unit]Before=` names `carlos-inference.service` and its `After=` does not; the gateway
  names the replicator in neither (no cycle); the replicator's `ExecStop=` is exactly the
  `-flush` line.
- [ ] **Step 1b: Existing tests this task breaks, updated in the same
  commit (P1-2).**
  - `group_maintenance_test.go:695` `TestGroupMaintenanceActionBinding` gains the entry
    `"restart-inference": func(f *applyFixture) error { f.a.restartInference(); return nil }`.
    The exemption at `:713` becomes a set,
    `void := map[string]bool{"restart-relay": true, "restart-inference": true, "rearm-pending": true}`,
    tested as `!void[name] && !errors.Is(err, errGroupMaintenance)`. The no-mutation
    (`len(f.calls) != 0`) and permit-not-consumed checks stay for every entry, so a void
    refusal still proves it did nothing.
  - `bootstrap_test.go:48` `TestSysusersCreatesMailer`: `want` becomes the mailer's line,
    then `u carlos-inference - "CARLOS inference gateway" - /usr/sbin/nologin`, then
    `g carlos-sockets -`. (`:66` `TestPrivilegedPlanCreatesMailer` passes unchanged: the
    mailer stays step 1.)
  - `host_test.go:1214` `TestBootstrapPrivilegedPlanEnrollsConsumers`: `want` gains the
    inference `useradd` as its third row, and `want[:7]` at `:1229-1230` becomes `want[:8]`.
  - `host_test.go:1110` `TestSystemctlPlanArmsTimers` and `:1369`
    `TestBootstrapPlanJSONNamesWhatALiveRunArms`: `u != relayUnitName` becomes
    `!slices.Contains(conditionArmed, u)` (`conditionArmed` a `[]string`), their comments
    naming the three condition-gated services.
  - `host_test.go:32` `expectedUnits` gains both unit files
    (`TestUnitsEmbedComplete`, `:109`, compares counts).
  - `managedboot_linux_test.go:1002` `TestManagedUnitClassification` (R3 P1-2): the
    template check exempts a named set, `singletons := map[string]bool{
    "carlos-inference.service": true, "carlos-inference-litestream.service": true}`, tested
    as `!singletons[u] && !strings.HasSuffix(...)`, and asserts both names are in
    `WorkloadUnits`.
  - `managedunits_test.go:269` `TestManagedUnitConditionTree` (R3 P1-2): after the
    admission marker, the two inference units' conditions are still unmet (no
    `vendor-key`) and every other gated unit's are met; then the fixture writes
    `etc/carlos-inference/vendor-key` under `tree.root`, and every gated unit's are met.
- [ ] **Step 2: Run** `go test ./internal/host -run 'Inference|Tmpfiles|Sysusers|PrivilegedPlan|EnabledUnits|ArmedServices|Bootstrap|SystemctlPlanArmsTimers|UnitsEmbedComplete|GroupMaintenanceActionBinding|ManagedUnitClassification|ManagedUnitConditionTree' -count=1`
  and `go test ./internal/managedboot -count=1`: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same, then the cross builds of `.`: PASS. Mutation checks (7):
  drop `ConditionPathExists` from the replicator; arm by suffix instead of the named set;
  drop `restartInference` from the rollback; let its error fail the apply; set
  `OOMScoreAdjust=1000`; order the replicator `After=` the gateway; drop
  `"restart-inference"` from `void` (the binding test must fail).
- [ ] **Step 5: Commit** `host: the inference units, their user and directories`.

### Task 6: Isolation tables (Opus; per-task Opus review: security gate)

**Files:** Modify `internal/host/units_isolation_test.go` (`:427`, `:681-760`),
every unit the derived guard names, `internal/host/claimunit_template.go:35`,
`internal/execsandbox/hardening.go:195` (`gvisorHidden`), the demo drop-in,
and `carlos-instance@.service:108`.

- The credential-inputs table (`:427`) gains `/etc/carlos-inference/vendor-key`
  and `/var/lib/carlos-inference/inference.db` (fable R3-14).
- `mailerPaths` (`:727`) becomes `ownUIDPaths`: the mailer's two plus
  `/etc/carlos-inference`, `/var/lib/carlos-inference` and
  `/run/carlos-inference`. The guard
  (`TestMailerPathsHiddenFromEveryTenantTemplate`, renamed
  `TestOwnUIDPathsHiddenFromEveryTenantTemplate`) keeps its derivation
  (a carrier hides `/run/carlos-control`, `:833`), its bind checks, its
  fourteen carriers and its `-` rule, now for every `ownUIDPaths` entry.
- **Owners are classed (R1-P1-2).** Both inference units hide the control
  channel, so they are carriers, and an unclassed carrier must hide all
  five paths, its own key, database and socket included. A table classes them:

  ```go
  var ownUIDOwners = map[string][]string{
      "carlos-inference.service":            {"/etc/carlos-inference", "/var/lib/carlos-inference", "/run/carlos-inference"},
      "carlos-inference-litestream.service": {"/var/lib/carlos-inference"},
  }
  ```

  `mailerHideProblems(unit)` becomes `ownUIDHideProblems(unit, owned
  []string)`, passed `ownUIDOwners[name]` (nil for tenants, whose check is
  unchanged). An owned path hidden (entry or ancestor) is `hides its own
  <path>`; every unowned path must still be hidden and unbound.
  `TestOwnUIDOwnersAreInferenceUnits`: every key is an embedded unit with
  `User=carlos-inference`, none a tenant carrier.
- Append ` -/etc/carlos-inference -/var/lib/carlos-inference -/run/carlos-inference`
  to the `InaccessiblePaths=` line of every unit the guard flags,
  `carlos-instance@.service:108` first (§5.1);
  `gvisorHidden` gains `-/etc/carlos-inference` after `-/etc/carlos-mailer`
  (its `/run` and `/var` views are already emptied, which the guard accepts
  as an ancestor hide), and the gVisor templates' line with it.
- `TestMailerHideGuard` becomes `TestOwnUIDHideGuard`, keeping its cases and adding, each
  with its problem substring: the gateway as owner, none; with `owned = nil`, three `but
  not` naming its own paths; the gateway plus
  `InaccessiblePaths=-/var/lib/carlos-inference`, `hides its own`; the gateway without
  `-/run/carlos-mailer`, `but not /run/carlos-mailer`; the gateway binding
  `/run/carlos-control/control.sock`, `back`; the replicator, then the gVisor template,
  without `-/etc/carlos-inference`, `but not`; `carlos-instance@` with that entry made
  required, `is not optional`.
- `TestInferenceUnitsSeeOnlyTheCredentials`: both units carry
  `TemporaryFileSystem=/etc/carlos:ro`; their only `Bind*Paths=` is
  `BindReadOnlyPaths=-/etc/carlos/credentials`; `InaccessiblePaths=` includes `-/data
  -/run/carlos -/run/carlos-control -/run/carlos-mailer -/etc/carlos-mailer`; the
  replicator's includes `-/etc/carlos-inference -/run/carlos-inference`.
- `TestNoCarlosUnitReachesInferencePaths`: no unit with `User=carlos` names
  an inference path in `ReadWritePaths=`, `StateDirectory=` or a bind.

- [ ] **Step 1: Failing tests** as above.
- [ ] **Step 1b: Exact-line pins the hides break, updated in the same
  commit (P1-2).** Each gains the same appended entries as its unit:
  - `units_rootfs_test.go:71` `TestRootfsNamespaceRestatesTheBinaryBlock`: the `dropped` key
    becomes the new binary line,
    `InaccessiblePaths=/etc/carlos /run/carlos-control -/run/carlos-mailer -/etc/carlos-mailer -/etc/carlos-inference -/var/lib/carlos-inference -/run/carlos-inference`,
    its reason naming the inference paths beside the mailer's (absent from an image root).
    The rootfs block is unchanged, so the both-direction checks (`:84-97`) pass.
  - `dbreads_test.go:127` `TestDBReadUnitsCarryTheSandbox`: the `carlos-dbread@.service`
    line with the three entries appended.
  - `demo_policy_test.go:26` `TestDemoPolicyRoundTrip`: the drop-in's
    second `InaccessiblePaths=` with the three appended.
  - `internal/execsandbox/hardening_test.go:26` and `:47` `TestGVisorHardening`, and
    `gvisor_units_test.go:30` (`TestGVisorMeasuredTemplates`):
    `/etc/carlos -/etc/carlos-mailer -/etc/carlos-inference -/etc/shadow -/etc/gshadow -/etc/ssh`.
  - `units_isolation_test.go:253` matches by substring and is unaffected.
- [ ] **Step 2: Run** `go test ./internal/host -run 'Isolation|OwnUID|SameUID|GVisorView|GVisorMeasured|MailerHide|InferenceUnits|NoCarlosUnit|CredentialInputs|RootfsNamespace|DBReadUnits|DemoPolicy' -count=1`
  and `go test ./internal/execsandbox -count=1`: FAIL.
- [ ] **Step 3: Implement** the template edits the guard asks for, nothing more.
- [ ] **Step 4: Run** the same: PASS. Mutation checks (7): drop the entry
  from `carlos-instance@.service`; make it non-optional; bind
  `/etc/carlos/relay-masters` back into the gateway; drop `-/data`; pass
  `nil` for every unit (no owner classes); skip the "hides its own" check;
  skip the unowned-path check for owners.
- [ ] **Step 5: Commit** `host: hide the inference key and database from every tenant`.

### Task 7: The provider boundary (Sonnet)

**Files:** Create `internal/inference/boundary_test.go`.

`TestInferenceImportsNoCloudSDK`, after `internal/edge/asset_boundary_test.go`:
`go list -deps github.com/carlosframework/platform/internal/inference/...`
(no `-test`) lists no package under `github.com/aws/`, nor
`internal/rootaws`, `internal/s3compat`, `internal/lease`, `internal/release`;
it also lists `internal/inference` itself and `modernc.org/sqlite` (so an
empty listing cannot pass). A second loop parses each non-test file's
direct imports for the same prefixes, so the message names the file.

- [ ] **Step 1:** Write it. **Step 2:** `go test ./internal/inference -run 'NoCloudSDK' -count=1`:
  PASS against plans 1 and 2 (a failure breaks R1: stop and report). Mutation check (1): a scratch file importing `internal/release`
  fails it; delete the scratch file.
- [ ] **Step 3: Commit** `inference: no cloud SDK under internal/inference (§11)`.

### Task 8: Noncurrent expiry for the replica (Sonnet)

**Files:** Modify `infra/modules/deployment-buckets/main.tf` (the
deployment bucket's lifecycle configuration) and its `*.tftest.hcl`.

A rule `inference-replica-noncurrent`, filter prefix `inference/`:
`noncurrent_version_expiration { noncurrent_days = 7 }` (the data buckets' restore window,
#336), and the delete-marker and multipart rules in a second rule as the module's `db-reads`
pair does (S3 refuses both in one). Current objects never expire. Also grep for code that
walks the deployment bucket's root (`List(ctx, "")`, `ListDirs(ctx, "")`) and confirm
nothing deletes, alarms on or counts an unknown top-level prefix; name what you checked in
the commit body.

- [ ] **Step 1:** A tftest run asserting both rules and their prefix.
- [ ] **Step 2:** `make tofu-test` (mocks only, no credentials): PASS.
- [ ] **Step 3: Commit** `infra: expire noncurrent inference replica versions`.
  Applying it to dev or the flagship is the coordinator's, under §18.1.

### Task 9: Docs (Sonnet; Task 0's approved copy only)

**Files:** Modify `docs/site/cli.md` (a `### carlos inference` section after
`### carlos relay`, `:2641`), `docs/site/nav.json` (a guide entry beside
`pdfs`); create `docs/site/inference.md`; regenerate `anchors.json` if the
docsite tests ask.

`### carlos inference` (this plan's half; plan 4 adds the customer and
operator verbs): what the gateway is; `serve` and `replicate` are what the
two units run, nothing to type; `restore confirm` is typed on the gateway
box after any restore, a move, or first start (D4); §7.1's move as this
plan implements it (D3); the one restore procedure (Global Constraints:
stop both in one command, check the replicator's `Result` is `success`,
remove `inference.db`, `-wal`, `-shm` **and `inference.db.home`**, start
both, confirm) and its 10 s window in one sentence; `CARLOS_DEPLOYMENT_DIR` boxes need a drop-in adding their
directory to `ReadWritePaths=`.

`docs/site/inference.md`, content list:

1. `CARLOS_INFERENCE` (§2.1): `url`, `key`, `identity`; any OpenAI SDK; the key is app-wide.
2. The model plane (§2.2, §2.3): paths, field groups, messages, headers,
   `max_completion_tokens`, statuses, the in-stream error.
3. The management plane (§4.2): the five endpoints, grant fields, two live tokens, what
   `DELETE`'s 200 promises, usage by pseudonymous label.
4. **The 7.5-minute note** (§4.2, ruling 13): a stream lives no longer than the token that
   admitted it; renew more often or lower `max_completion_tokens`.
5. **The Pi `models.json` block** (§2.2): `api: "openai-completions"`, `supportsDeveloperRole:
   false`, `maxTokensField: "max_completion_tokens"`, `supportsReasoningEffort` per alias with
   `thinkingFormat: "openai"`, `input: ["text"]`, no `samplingParams`; exact shape from the Pi
   version plan 1's fixtures pin.
6. **Residency** (ruling 6): one gateway per deployment; other regions' prompts cross to it.
7. **Retention**, exactly: "the CARLOS gateway retains no prompt or completion" (ruling 8),
   and why `store: true` is refused.
8. Retries are new charges; a task token confines spend, models and time, not network reach
   (§3, §8.6).

- [ ] **Step 1: Failing test** `TestInferencePageModelsBlockParses`
  (`internal/docsite`): the page's `json` fence holding `openai-completions`
  parses as JSON and carries each §2.2 setting.
- [ ] **Step 2:** Write the pages. **Step 3: Run** `go test ./internal/docsite . -run 'DocSite|Fence|Anchor|Link|Nav|CLI|Inference' -count=1`: PASS.
- [ ] **Step 4: Commit** `docs: carlos inference and the inference guide`.

### Task 10: The storage integration check (Opus; run by the controller)

**Files:** Create `internal/host/inference_storage_rootrunner_linux_test.go`
(`//go:build linux && rootrunner`), on the root-runner harness the existing
`*_rootrunner_linux_test.go` files use.

**CI and the dev box, honestly.** CI vets this file (`-tags rootrunner`) and runs tasks 1
to 9 (unit and config text, the gate on real files, `Serve`, `EnsureDatabase` and `Flush`
against fakes); it has no litestream, systemd or second uid. **Only the root runner (a
disposable dev EC2 box) runs this check**, by the controller, with the coordinator's go.

Fixture, both legs: `carlos bootstrap` on the runner; litestream 0.5.15
staged; the key file (0640 `root:carlos-inference`) naming plan 1's vendor
fake on loopback; a test-key-signed authority object in the bucket and its
public key as `CARLOS_RELEASE_PUBKEY`; sentinels for the nine unset names
in `host.env`.

- **EC2 leg** (`TestInferenceStorageEC2`): `CARLOS_DEPLOYMENT_BUCKET` is a
  scratch bucket the runner's role can write (named by
  `CARLOS_RR_INFERENCE_BUCKET`; skip with that reason when unset).
  Credentials come from IMDS only: no `AWS_*` key in `host.env`, no
  `/etc/carlos/credentials`.
- **Off-cloud leg** (`TestInferenceStorageOffcloud`): MinIO on loopback
  (`CARLOS_RR_MINIO`, as the lease's MinIO test), `CARLOS_S3_ENDPOINT` set,
  static keys in `/etc/carlos/credentials` (repaired to `root:carlos 0640`
  by bootstrap), `AWS_SHARED_CREDENTIALS_FILE` in `host.env`, and a test
  drop-in `IPAddressDeny=169.254.169.254/32 fd00:ec2::254/128` on both
  units so IMDS is unreachable.

Each leg asserts, in order:

1. Both units start; the gateway's `/proc/<pid>/status` shows uid
   `carlos-inference` and group `carlos` among its groups; its `environ`
   holds none of the nine names and does hold the store's environment.
2. From the gateway's mount namespace (`nsenter -m -t <pid>`):
   `/etc/carlos/credentials` readable (off-cloud) or absent (EC2);
   `/etc/carlos/relay-masters`, `/etc/carlos/host.env`, `/data` and
   `/run/carlos-control` not reachable. As uid `carlos` (`setpriv`):
   `vendor-key` and `inference.db` cannot be opened.
3. A new database is pending; the replicator logs that it waits and the
   bucket holds no replica object; `restore confirm` prints the approved
   layout; `-accept <fp>` clears it; the gateway answers `GET /v1/models`
   on `127.0.0.1:8470`.
4. The gateway reads and writes the bucket: its heartbeat object appears
   under `control/inference-ack/<label>.json` with the label `host.BoxLabel`
   computes outside the unit, and a credit in the object is folded.
5. Replication: a replica object appears under the fixed prefix within a
   minute of the fold.
6. Restore onto a fresh directory: stop both units, note the newest replica object's key and
   ETag, move `/var/lib/carlos-inference` aside, re-run tmpfiles, start the gateway: it
   restores, is pending with "restored from the replica", and the printout shows the folded
   credit. **Then `systemctl start carlos-inference-litestream`** (`Before=` only orders).
   While pending: the replicator is `active`, its `MainPID`'s `exe` is `/opt/carlos/carlos`
   (not yet exec'd), its journal holds the approved waiting line, and after two ticks the
   newest replica object is still the noted one. Confirm; within a minute that `MainPID`'s
   `exe` is litestream and a newer object appears; fold a second credit, and a restore to a
   scratch path with the same config contains it.
7. Same-box restore of a post-confirmation snapshot (R13). **7a, supported path:** stop both
   (the replica now holds a post-confirmation state with this marker and `write_seq`);
   remove `inference.db`, `-wal`, `-shm`, leaving `.home`; start both: `.home` is gone, the
   gateway is pending with "restored from the replica", the replicator waits. **7b, hand
   restore keeping the sidecar:** confirm (plan 1 rotates the marker); fold a third credit,
   wait for its replica object, restore the replica to `/root/snap.db`; fold a fourth; stop
   both; copy the snapshot over `inference.db` (owner and mode kept), drop `-wal`/`-shm`,
   keep `.home`; start both: pending with "file changed" (marker equal, `write_seq` lower),
   no fourth credit, the replicator waits. Remove `/root/snap.db`; confirm, so step 8 has a
   serving gateway.
8. `systemctl stop carlos-inference` returns within 35 s with a stream
   open on the vendor fake.
9. **A settlement committed during the drain survives the procedure (P1-1).** Start the
   gateway; open a stream the vendor fake holds; note the account's balance; run
   `systemctl stop carlos-inference carlos-inference-litestream` (in the background); once
   the gateway is `deactivating`, tell the fake to finish the stream, so it settles inside
   the drain. When the stop returns: the replicator's `Result` is `success` and its
   journal's "final WAL shipped" line is later than the gateway's exit
   (`InactiveEnterTimestamp`). Remove `inference.db`, `-wal`, `-shm`, `.home`; start both:
   pending with "restored from the replica", and the printout's last settlement is later
   than the stop's start and the balance is below the noted one. **9b, off-cloud leg only:**
   confirm; stop MinIO; finish one stream (the gateway serves on its cached authority
   object); stop both: the replicator's `Result` is not `success` and its journal holds
   "replica behind"; start MinIO and both units, stop both again: `success`.

- [ ] **Step 1:** Write the file; `go vet -tags rootrunner ./internal/host`.
- [ ] **Step 2: Commit** `host: the inference storage check for the root runner`.
- [ ] **Step 3 (controller):** with the coordinator's go, run each leg
  alone on a fresh runner; record the output and the tip on the branch's
  discussion; tear the runner and the scratch bucket's objects down.

### Task 11: Census, code health, the gate (controller)

- [ ] **Step 1:** `make census-card`; a CLAIMS file covering every changed
  root-side unit: bootstrap's new user, dirs, tmpfiles and sysusers lines;
  the arming set; `restartInference`; the template hides. For each: what
  it writes, who else writes it, what it decides. `make census-propose
  NAME=inference-box CLAIMS=<file>`; commit the overlay, chain line and card.
- [ ] **Step 2:** Astra census review (brief from `REVIEW-BRIEF-TEMPLATE.md`,
  the card and the diff); record the verdict with the tip.
- [ ] **Step 3:** `make code-health` (record lowered counts with
  `make code-health-record` if any fell); `make staticcheck`; `gofmt -l .`.
- [ ] **Step 4:** The full gate once, here: `go build ./... && go vet ./... && make test`,
  `make race`, the three cross builds, `make tofu-test`. Push; read
  `amadan ci status`.

### Task 12: Whole-branch review and hand-off (controller)

- [ ] **Step 1:** Whole-branch Astra review of plan 3's diff with plans 1
  and 2 as context (template brief; round history carried; three rounds at
  most; stop at the first round with no P1). The brief names Review Focus
  1 to 7 and D1 to D10.
- [ ] **Step 2:** Apply P2s; P3s to the branch's follow-up list.
- [ ] **Step 3:** CI green on the tip; report to the coordinator. No merge:
  plans 1 to 3 merge with plan 4 (§18.2).
- [ ] **Step 4: Switch-on hand-off, not done here.** Name for the coordinator, in order,
  what dev switch-on needs from this plan: §18.1's approval for the key; the key staged at
  `/etc/carlos-inference/vendor-key` (0640 `root:carlos-inference`) on the chosen box;
  `systemctl start carlos-inference carlos-inference-litestream`; `carlos inference restore
  confirm`, then `-accept`; the box label from the printout into `CONSOLE_INFERENCE_BOX`;
  the registry route row (platform work under production approval, spec §5.1 and §18.1;
  R10): `127.0.0.1:8470`, `Kind: "service"`, `-unit carlos-inference.service`, hibernation
  off; the A record; the deployment bucket's lifecycle rule applied; the smoke.

## Sibling requests

- **Plan 1:** none open. R18 settled `store.Check` and `wire.Caps`'s tags (D6 uses them).
  Notice only: `ReadWriteSeq` reads `meta.home` and `meta.write_seq` by key; a rename must update it.

## Review history

Budget: three Astra rounds (AGENTS.md stopping rules); each brief and
handoff carries this history.

**Round 1** (`CODEX-FINDINGS-INFERENCE-PLAN-3-R1.md`: NOT READY, 3 P1, 3 P2):

- P1-1: R13 `write_seq`; `Ensure` deletes `.home` first; one procedure; 10 s window stated; Tasks 2, 3, 10 step 7 test post-confirm snapshots.
- P1-2: `ownUIDOwners` classes the two units (bound to their user); tenant checks kept; `TestOwnUIDHideGuard` cases for both classes.
- P1-3: Task 10 step 6 starts the replicator, asserts it waits un-exec'd while pending, then resumes after confirm.
- P2-4: `Serve` resolves the label before evidence; `TestServeWaitsForBoxLabel` asserts the label and heartbeat keys.
- P2-5: required `VendorEntry.Caps`, `KeyFile.Caps`, passed as `HTTPConfig.Caps`; `TestServeBuildsAdaptersWithKeyFileCaps`.
- P2-6: scratch via `mktemp -d "$TMPDIR/..."` or `~/.cache`, removed after; Go caches at defaults.

**Round 2** (`CODEX-FINDINGS-INFERENCE-PLAN-3-R2.md`: NOT READY, 2 P1, 2 P2):

- P1-1: replicator `Before=` the gateway (one stop stops the gateway first); `ExecStop=` `replicate -flush` waits for the replica's `write_seq` to reach the database's; procedure checks `Result=success` before deleting; Task 10 step 9 restores a drain settlement.
- P1-2: Tasks 5 and 6 Step 1b name each broken test (file:line) and its update; their runs include them.
- P2-3: D6 and the key-file fixture use R18's six tags; `DeveloperRole` refused.
- P2-4: confirm re-reads the store's flag after an error: confirmed-but-recovery-failed is 200 with `recovery_error`; tested on the real store.

**Round 3** (`CODEX-FINDINGS-INFERENCE-PLAN-3-R3.md`: NOT READY, 2 P1). Fixes applied per Astra R3; no R4, coordinator ruling 2026-11-30. The per-task build reviews re-check these areas specifically.

- P1-1: `Flush` takes the stopped database's marker and `write_seq` together and accepts only a replica with that marker at or above that `write_seq`, so step (3)'s deletion needs both; `TestFlushRefusesAnotherHistory`, Task 3.
- P1-2: Step 1b exempts the two named units from the template check and makes the condition tree need admission plus `vendor-key`; both tests in Task 5's run.
