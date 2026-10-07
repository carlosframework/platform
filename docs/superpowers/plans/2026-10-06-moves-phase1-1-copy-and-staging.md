# Moves Phase 1, Plan 1: Copy and Staging Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Give a move an identity, a journal, a claim, a per-operation staging layout whose copies can be sealed by version, the files archive, the timers snapshot, and the readiness checks that decide `ready`, with nothing yet cutting over.

**Architecture:** A new pure package `internal/moves` holds the protocol's data shapes and arithmetic (ids, seal, archive, timers digest, env report, budget, readiness, floor). `provision.MoveState` grows the record journal of spec §7.2 and `provision.MoveStart` joins `MoveRequest` (the legacy transitions stay while the switch is off, index D13). `internal/hostclaim` gains `BeginMove` and `Touch` (K2, K12). `internal/lease` learns to record copy version ids. `internal/host/movespass.go` is extended: preparing rounds mirror into `moves/<host>/<id>/replica/` under the staging-work lease, publish the archive and the launch report, and promote to `ready` only on a fresh passing target report and source readiness. The console's request door becomes operator-only and CASes the claim before it writes the record.

**Tech Stack:** Go 1.25, modernc sqlite, litestream v0.5.14 and superfly/ltx v0.5.1 (pinned), AWS SDK v2 S3, `github.com/klauspost/compress/zstd` (new, pure Go), the repository's `release.Store`, `lease`, `hostclaim`, `genselect`, `registry`, `provision`, `appconfig` packages.

**Spec:** `docs/superpowers/specs/2026-10-02-move-any-app-design.md` rev 7.22: §3, §4, §6.1, §6.2, §7.1, §7.2, §7.3, §8, §10, §11, §12 (door), §19.2 K2, K5, K12. Index: `2026-10-06-moves-phase1-0-index.md`.

**Plan revision:** rev 7 (after the round-6 Plan 1 review, `CODEX-PLAN1-REVIEW-R6.md`; revs 5 and 6 answered rounds 4 and 5; all dispositions in the index). **Build order:** 0, 1, 2, 3, 4, 5, 6, 7, **12**, 7b, 8, 9, 10, 11, 13, 14, 15, 16: Task 12 (the `hold_op` column) is built before Task 7b, whose `heldStageAuthority` reads it (round-6 finding 1); every other task follows its number. **Build target: `origin/main` at d649d8d4 or later** (claim Plan 6, the box wiring for C1 to C4, merged 2026-10-06; inert while `CARLOS_HOST_CLAIM` is unset). Every API this plan names was checked against `origin/main` at 1c43c2ce and the line numbers re-checked at d649d8d4: `boxchoice.go`'s signatures and the absence of a production caller, `Claim.Validate`'s location grammar, the two system units' direct `carlos.prev` exec, the edge unit's `ProtectSystem=strict`, `edge.go`'s cache-before-activator order, `agentOwnedVars` and `startChild`'s unconditional `ListenControl`, `LoadMergedHost`'s single etag, `objstore.GetIn`, `leasetest`'s create-only `PUT`, `cgroup.Prepared`'s method set, `s3Mirror`'s `Copy`, `stageBlocked`'s error classes (`adopt.go:256`), the existing `LiveVersion` (`versions.go:290`), `decidePrev`'s `.prev version` call, `MirrorPrefix`'s two receipt branches and `GetRecord`'s `*Record`.

## Global Constraints

- Gate before every commit: `go build ./...`, `go vet ./...`, `go test ./... -count=1`, `gofmt -l .` clean, `make test`; cross-compile `GOOS=darwin`, `GOOS=windows`, `GOOS=linux GOARCH=arm64`. Sandboxed Go: `export GOCACHE=$TMPDIR/gocache GOFLAGS=-buildvcs=false`.
- Tests run serial and niced (`nice -n 10 go test -p 1 ...`); no simulation sweeps.
- Copy: no em dashes; every user-facing string is listed for the copy gate (Plan 6 Task 7) with the id from spec §20 where one exists.
- Wire shapes are additive: new record fields `omitempty`, new columns with defaults.
- Move ids are `mv_` and rollback ids `rb_` plus 26 lowercase base32 characters (§3).
- The readiness bar is 16 MiB (`defaultMoveReadyDelta`), the report freshness bound is 10 minutes, the default cut window is 120 s, `open_budget` is 5 s (§7.3).
- The archive cap is 256 MiB enforced while streaming; regular files and directories only (§8.1).
- Phase 1 moves one exec-backed hibernating `kind:"instance"` record between non-home placements; everything §7.1 lists is refused at the door and at every box step.
- Cold only (P7, claim rev 6.27 §1.1; index D14): no task here or later passes a warm admission or writes a certificate. The operator-off switch `CARLOS_MOVES_PHASE1` (index D13) gates every entry point from this plan on; its default is off.

## Review Focus

1. A record whose `move` was written by a v0.22 console (`MoveState` without `id`) must be refused by the new worker on every pass, logged once a minute, and never mirrored or cut. Test in Task 2 (`TestMoveStateLegacyRecordIsRefused`).
2. A `move.json` the source itself wrote but whose ledger entry was lost in a crash must be accepted without reading it back (M17 forbids the read), and a lane holding another move's `move.json` must be caught by the target, which can read it, so the move never becomes ready. Tests in Task 14 (`TestStagingMoveJSONReplayAfterLostLedger`) and the target-side `TestTargetReportPassFlagsEachCheck` (T9's lane case).
3. A files directory containing a symlink must refuse the archive with the path, and the round must keep mirroring the replica (the refusal is reported in `target.json`'s T5 input, not fatal to the move until the cut). Test in Task 7 (`TestArchiveRefusesSpecialFiles`).
4. An operator who names the instance's own current region, or a region outside the manifest's `regions`, gets the refusal sentence and no claim write. Test in Task 4 (`TestMoveDoorRefusesWithoutClaimWrite`).
5. A target report older than 10 minutes, even one that passed, must not promote `ready`; a stale report after `ready` must demote nothing (the cut re-checks freshness at `admitted`, Plan 2). Test in Task 11 (`TestReadyNeedsFreshReports`).

---

## File structure

| path | responsibility |
|---|---|
| `internal/moves/ids.go` | op id minting and validation |
| `internal/moves/staging.go` | staging keys: `moves/<host>/<id>/{replica/,files/,timers/,move.json}`, return lanes, `moves/_lane/<id>`, report and evidence keys in the deployment bucket |
| `internal/moves/seal.go` | `Seal` and its JSON form for `op.journal["seal"]` |
| `internal/moves/archive/archive.go` | tar+zstd build with the cap and the special-file refusal; `Manifest` |
| `internal/moves/archive/seal.go` | AES-256-GCM chunked sealing with a data key sealed by `appconfig.Seal`; open and verify |
| `internal/moves/timers.go` | timers snapshot encoding and the canonical digest |
| `internal/moves/envreport.go` | HMAC launch report and the T3 comparison classes |
| `internal/moves/budget.go` | T11 arithmetic (ported from `internal/sim/hostlife/budget_test.go`) |
| `internal/moves/readiness.go` | `TargetReport`, `SourceReport`, `Ready` |
| `internal/moves/floor.go` | `ProtocolVersion`, `control/moves-protocol.json` |
| `internal/moves/lease.go` | the staging-work lease and the `SafeUntil` guard |
| `internal/provision/provision.go` | `MoveState` journal fields, states, phases, `MoveStart`, `Manifest.Moves` |
| `internal/hostclaim/move.go` | `BeginMove`, `Touch` |
| `internal/lease/mirror.go` | `VersionedCopier`, receipt version ids, `MirrorRound.Versions` |
| `internal/registry/registry.go` | `hold_op` column, `SetHold`, `ReleaseHold` |
| `internal/host/edgesfile.go` | `moves_protocol` |
| `internal/host/systemapply.go` | the floor refusal on activation |
| `internal/host/movespass.go` | preparing and ready rounds on the new layout |
| `internal/host/movesreport.go` | the target's readiness report and the source's launch report |
| `internal/activator/backend_exec.go` | `LaunchEnvironment` exported |
| `internal/console/apiinstancemove.go` | operator-only mutations, the door's refusals and claim CAS |

---

### Task 0: The switch boundary

**Files:**
- Create: `internal/moves/switch.go`, `internal/moves/switch_test.go`
- Modify: `internal/console/server.go` (`Config.MovesEnabled bool`), `cmd/console/main.go` (the `console.NewServer(console.Config{...})` literal at `main.go:283`, where `CONSOLE_ORIGIN` and `CARLOS_RELEASE_PUBKEY` are read: that is where the console reads its environment, not `server.go`), `internal/host/movespass.go` (`moveCfg.Enabled`, set in `armMovesPass` from `moves.Enabled(os.Getenv)`)

**Interfaces:**
- Produces: `moves.SwitchEnv = "CARLOS_MOVES_PHASE1"`; `moves.DefaultEnabled = false` (a compiled constant the copy gate reads, Task 15); `moves.Enabled(getenv func(string) string) bool` (`"on"`, `"1"`, `"true"` → true; `""` → `DefaultEnabled`; anything else → false with no panic); `console.Config.MovesEnabled`; `moveCfg.Enabled`.
- **The rule for every task of this series (index D13):** with the switch off, `main` behaves exactly as it does today, legacy move protocol included: the existing `MoveRequest` door under the Instance role, the existing worker (preparing, ready, the staging-wins cut, aborting), and `promoteStagedReplica` all stay reachable and unchanged while the switch is off. New code is reached only when the switch is on. Tasks therefore add beside the legacy path and never delete it; the legacy path is retired in one final task after Paul approves the copy record and the default flips (Plan 6 Task 8 names it). A legacy record (`Move.Legacy()`) is the legacy path's; an id'd record is the new path's; when the switch is off, an id'd record is skipped with one log line a minute (none exists in production while the switch has never been on).

- [ ] **Step 1: Write the failing test**

```go
package moves

import "testing"

func TestSwitchIsOffByDefault(t *testing.T) {
	if DefaultEnabled {
		t.Fatal("the Phase 1 switch must default to off until the copy record is approved")
	}
	env := map[string]string{}
	get := func(k string) string { return env[k] }
	if Enabled(get) {
		t.Fatal("unset is off")
	}
	for _, v := range []string{"on", "1", "true"} {
		env[SwitchEnv] = v
		if !Enabled(get) {
			t.Fatalf("%q should enable", v)
		}
	}
	for _, v := range []string{"off", "0", "false", "yes", " on"} {
		env[SwitchEnv] = v
		if Enabled(get) {
			t.Fatalf("%q should not enable", v)
		}
	}
}
```

- [ ] **Step 2: Run to verify it fails**: `nice -n 10 go test ./internal/moves -run TestSwitchIsOffByDefault -count=1` → FAIL, undefined.
- [ ] **Step 3: Implement**

```go
package moves

// SwitchEnv is the operator-off switch of Phase 1 (index D13): every move
// entry point is behind it, and its default is off until the copy record
// is approved.
const SwitchEnv = "CARLOS_MOVES_PHASE1"

// DefaultEnabled is the compiled default. The copy gate
// (approved_copy_test.go) requires it false while any copy row is pending.
const DefaultEnabled = false

// Enabled reads the switch. Unset means the default; "on", "1" and "true"
// enable; anything else is off.
func Enabled(getenv func(string) string) bool {
	switch getenv(SwitchEnv) {
	case "":
		return DefaultEnabled
	case "on", "1", "true":
		return true
	}
	return false
}
```

In `server.go`, `Config.MovesEnabled bool` with the doc "the Phase 1 moves switch (moves.Enabled)"; in `cmd/console/main.go:283`'s `console.Config{...}` literal, `MovesEnabled: moves.Enabled(os.Getenv)`. The unit test covers the parser; the wiring is one field in a literal `cmd/console` has no test seam for, so it is checked by `go vet ./cmd/console` here and by Plan 7's rehearsal P-1, which turns the switch on per deployment and sees the new door answer (an unwired field would leave the legacy door answering, which P-1's first request detects). In `armMovesPass`, `cfg.Enabled = moves.Enabled(os.Getenv)`; `movesPass` reads it (Task 14 uses it). Console tests set `fx.srv.cfg.MovesEnabled = true` where they exercise the new door (Task 4).

- [ ] **Step 4: Run** → PASS; `go build ./...`.
- [ ] **Step 5: Commit**: `git commit -m "moves: the Phase 1 switch, off by default (index D13)" ...`

---

### Task 1: Operation ids

**Files:**
- Create: `internal/moves/ids.go`, `internal/moves/check.go`, `internal/moves/floor.go` (the package `internal/moves` already exists on `main` at d649d8d4 with `install_contract.go`: `InstallManifest` and `ErrAttemptOver`, claim Plan 6's shared contracts; these files join it)
- Test: `internal/moves/ids_test.go`, `internal/moves/check_test.go`, `internal/moves/floor_test.go`

**Interfaces:**
- Produces: `moves.NewMoveID(r io.Reader) (string, error)`, `moves.NewRollbackID(r io.Reader) (string, error)`, `moves.ValidOpID(id string) bool`, `moves.OpIDKind(id string) string` ("move" | "rollback" | ""); and, in `check.go`, `moves.Check{OK bool; Reason string}`, the shared result type Tasks 7b, 11 and 14 consume. It lives here, in the first task of the package, so Task 7b's `NextSpawnStrict(host) moves.Check` compiles before Task 11 exists (round-4 finding 2); `TestCheckZeroValueFails` pins that a zero `Check` is not OK. Also here, in `floor.go` (moved from Task 13 in rev 6: Task 4's door reads them, which was a forward dependency): `moves.ProtocolVersion = 1`; `moves.FloorKey = "control/moves-protocol.json"`; `moves.Floor{Min int \`json:"min"\`; MinRelease string \`json:"min_release"\`}`; `moves.ReadFloor(ctx, s release.Store) (*Floor, error)` (absent → `nil, nil`); `moves.ReleaseAtOrAbove(version, minRelease string) (bool, error)` (`golang.org/x/mod/semver` on `v`-prefixed strings; confirm `x/mod` is in `go.mod`, else `release`'s own comparison, grep `func Compare` there); `TestFloorReadAndCompare` (absent floor is nil; a written floor reads back; `v0.23.0`, `v0.24.1` at or above `v0.23.0`, `v0.22.9` below).

- [ ] **Step 1: Write the failing test**

```go
package moves

import (
	"crypto/rand"
	"regexp"
	"testing"
)

func TestOpIDsAreShapedBySpec(t *testing.T) {
	// §3: mv_ or rb_ plus 26 lowercase base32 characters.
	shape := regexp.MustCompile(`^(mv|rb)_[a-z2-7]{26}$`)
	mv, err := NewMoveID(rand.Reader)
	if err != nil || !shape.MatchString(mv) {
		t.Fatalf("move id %q, err %v", mv, err)
	}
	rb, err := NewRollbackID(rand.Reader)
	if err != nil || !shape.MatchString(rb) {
		t.Fatalf("rollback id %q, err %v", rb, err)
	}
	if !ValidOpID(mv) || !ValidOpID(rb) || OpIDKind(mv) != "move" || OpIDKind(rb) != "rollback" {
		t.Fatal("valid ids refused or misclassified")
	}
	for _, bad := range []string{"", "mv_", "MV_abcdefghijklmnopqrstuvwxyz", "mv_abcdefghijklmnopqrstuvwxy1", "mv_abcdefghijklmnopqrstuvwxyz/", "xx_abcdefghijklmnopqrstuvwxyz"} {
		if ValidOpID(bad) || OpIDKind(bad) != "" {
			t.Fatalf("%q accepted", bad)
		}
	}
	if a, _ := NewMoveID(rand.Reader); a == mv {
		t.Fatal("two ids equal")
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `nice -n 10 go test ./internal/moves -run TestOpIDsAreShapedBySpec -count=1`
Expected: FAIL, `undefined: NewMoveID`.

- [ ] **Step 3: Write minimal implementation**

```go
// Package moves holds the move protocol's data shapes and arithmetic
// (move-any-app design rev 7.18). It imports no activator, registry
// writer or console: everything here is pure so the box, the console and
// the CLI agree on one definition.
package moves

import (
	"encoding/base32"
	"fmt"
	"io"
	"regexp"
)

// opIDShape is §3: a role prefix and 26 lowercase base32 characters (16
// random bytes, no padding).
var opIDShape = regexp.MustCompile(`^(mv|rb)_[a-z2-7]{26}$`)

var lowerBase32 = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

func newID(prefix string, r io.Reader) (string, error) {
	var b [16]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return "", fmt.Errorf("moves: mint %s id: %w", prefix, err)
	}
	return prefix + "_" + lowerBase32.EncodeToString(b[:]), nil
}

// NewMoveID mints a move id. The console mints it at the request door and
// it names the operation in the claim, the record and every staging key.
func NewMoveID(r io.Reader) (string, error) { return newID("mv", r) }

// NewRollbackID mints a rollback id, minted by whichever actor wins the
// rollback CAS (§7.8).
func NewRollbackID(r io.Reader) (string, error) { return newID("rb", r) }

// ValidOpID reports whether id has §3's shape. Op ids are opaque beyond
// this: they are never compared for order (claim rev 6.1 Q1).
func ValidOpID(id string) bool { return opIDShape.MatchString(id) }

// OpIDKind is "move", "rollback" or "" for an id of neither shape.
func OpIDKind(id string) string {
	switch {
	case !ValidOpID(id):
		return ""
	case id[:3] == "mv_":
		return "move"
	default:
		return "rollback"
	}
}
```

- [ ] **Step 4: Run test to verify it passes**

Run: `nice -n 10 go test ./internal/moves -run TestOpIDsAreShapedBySpec -count=1`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/moves/ids.go internal/moves/ids_test.go internal/moves/check.go internal/moves/check_test.go internal/moves/floor.go internal/moves/floor_test.go go.mod go.sum
git commit -m "moves: operation ids, the Check result type and the protocol floor types (spec §3, §11)

Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>"
```

---

### Task 2: The record's move journal

**Files:**
- Modify: `internal/provision/provision.go:900-1070` (`MoveState`, states, transitions), `internal/provision/provision.go:226-260` (`Manifest`)
- Modify: `internal/console/apiinstancemove_test.go`, `internal/host/movespass_test.go` (new tests only, written with `MoveStart`; every existing `MoveRequest` caller, `apiinstancemove.go:233` included, stays exactly as it is: index D13)
- Test: `internal/provision/move_test.go`

**Interfaces:**
- Produces: the extended `provision.MoveState` below; `Record.LastMove *MoveOutcome \`json:"last_move,omitempty"\`` beside `Record.Move` (`provision.go:58`); `MoveGuard` and the guarded transitions `MoveGuardedPromoteReady`, `MoveGuardedCut`, `MoveGuardedAbort`, `MoveGuardedAbortComplete` (below); the legacy `MoveRequest`, `MovePromoteReady`, `MoveMarkCutting`, `MoveAbort`, `MoveAbortComplete`, `MoveComplete` unchanged; state constants `MovePreparing, MoveReady, MoveCutting, MoveReverting, MoveAborting, MoveLanding, MoveCommitted, MoveRollingBack, MoveStuck`; `provision.MoveStart{ID, Incarnation, From, To, Cut, By string; Now time.Time}` and `provision.MoveStartTransition(p MoveStart) func(*Record) error`; `(m *MoveState) Legacy() bool`; `Manifest.Moves *MovesManifest{ReadyPath string}`; `(m Manifest) ReadyPathOrDefault() string`; `provision.InstanceStoreEnv(rec *Record) string` (`rec.Environment`, or `rec.Slug` when it has none: the store name the create door stamps, `apiinstances.go:1074-1079`; `GetRecord` returns `*Record`, `provision.go:1128`; shared by the console door (Task 4) and the host round (Task 14), which cannot see a console-local helper, round-5 finding 1).
- **Shared contract type, imported and not defined:** `provision.MoveInputs` is **on `main` at d649d8d4** (`internal/provision/moveinputs_contract.go`, claim Plan 6: `BundleETags map[string]string \`json:"bundle_etags,omitempty"\`; OverlayETag string \`json:"overlay_etag,omitempty"\`; Release string \`json:"release,omitempty"\`; FilesPlain string \`json:"files_plain,omitempty"\`; EnvReport string \`json:"env_report,omitempty"\``, the shape this plan was written to). **This task does not define it**: the journal below uses the existing type (`*MoveInputs` in `MoveState.Inputs` and `MoveRollback.RecoveryInputs`), and a second declaration would fail the build.
- Later plans add the phase transitions (Plan 2 Task 1 the cut phases, Plan 2 Task 8 the landing phases, Plan 4 Task 1 the rollback phases).

- [ ] **Step 1: Write the failing test**

```go
package provision

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func moveTestRecord(t *testing.T, s release.Store) Record {
	t.Helper()
	rec := Record{Schema: 1, Host: "a.go.example.com", Slug: "s", App: "app", Account: "bab", Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC()}
	if err := CreateRecord(context.Background(), s, rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestMoveStartWritesTheJournalHead(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec := moveTestRecord(t, s)
	now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	p := MoveStart{ID: "mv_abcdefghijklmnopqrstuvwxyz", Incarnation: strings.Repeat("ab", 32), From: "ie", To: "uk", Cut: "auto", By: "ops@example.com", Now: now}
	got, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, MoveStartTransition(p))
	if err != nil {
		t.Fatal(err)
	}
	m := got.Move
	if m.ID != p.ID || m.Incarnation != p.Incarnation || m.From != "ie" || m.To != "uk" || m.Cut != "auto" || m.RequestedBy != p.By || m.State != MovePreparing || !m.RequestedAt.Equal(now) || m.UpdatedAt.IsZero() || m.Legacy() {
		t.Fatalf("journal head: %+v", m)
	}
	if got.Region != "ie" {
		t.Fatal("the request moved the region")
	}
	// Refusals: in flight, same region, a replica, a bad id, a bad cut mode.
	for name, bad := range map[string]MoveStart{
		"in flight": p,
	} {
		if _, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, MoveStartTransition(bad)); !errors.Is(err, ErrMoveConflict) {
			t.Fatalf("%s: err %v, want ErrMoveConflict", name, err)
		}
	}
	s2 := release.NewDirStore(t.TempDir())
	rec2 := moveTestRecord(t, s2)
	for name, bad := range map[string]MoveStart{
		"same region": {ID: p.ID, Incarnation: p.Incarnation, From: "ie", To: "ie", Cut: "auto", Now: now},
		"bad id":      {ID: "mv_short", Incarnation: p.Incarnation, From: "ie", To: "uk", Cut: "auto", Now: now},
		"bad cut":     {ID: p.ID, Incarnation: p.Incarnation, From: "ie", To: "uk", Cut: "sometime", Now: now},
		"wrong from":  {ID: p.ID, Incarnation: p.Incarnation, From: "us", To: "uk", Cut: "auto", Now: now},
		"no inc":      {ID: p.ID, To: "uk", From: "ie", Cut: "auto", Now: now},
	} {
		if _, err := SetRecordMove(context.Background(), s2, rec2.Account, rec2.App, rec2.Host, MoveStartTransition(bad)); !errors.Is(err, ErrMoveConflict) {
			t.Fatalf("%s: err %v, want ErrMoveConflict", name, err)
		}
	}
	replica := Record{Schema: 1, Host: "r.go.example.com", Slug: "s", App: "app", Account: "bab", Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC(), Role: "replica"}
	if err := CreateRecord(context.Background(), s2, replica); err != nil {
		t.Fatal(err)
	}
	if _, err := SetRecordMove(context.Background(), s2, "bab", "app", replica.Host, MoveStartTransition(p)); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("replica: %v", err)
	}
}

// Review Focus 1: a move a v0.22 console wrote has no id. The journal
// calls it legacy; the legacy transitions still drive it (the legacy path
// stays while the switch is off, Task 0), and no guarded transition
// accepts it.
func TestMoveStateLegacyRecordIsRefusedByTheGuard(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec := moveTestRecord(t, s)
	if _, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, MoveRequest("uk", time.Now())); err != nil {
		t.Fatal(err)
	}
	got, _ := GetRecord(context.Background(), s, rec.Account, rec.App, rec.Host)
	if !got.Move.Legacy() {
		t.Fatal("an id-less move is legacy")
	}
	g := MoveGuard{ID: "mv_abcdefghijklmnopqrstuvwxyz", Incarnation: strings.Repeat("ab", 32)}
	if _, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, MoveGuardedPromoteReady(g, time.Now())); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("guarded promote on a legacy move: %v", err)
	}
	// The legacy transitions still work, unchanged.
	if _, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, MovePromoteReady(time.Now())); err != nil {
		t.Fatal(err)
	}
	if _, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, MoveAbort()); err != nil {
		t.Fatal(err)
	}
}

func TestGuardedAbortLegalStates(t *testing.T) {
	g := MoveGuard{ID: "mv_abcdefghijklmnopqrstuvwxyz", Incarnation: strings.Repeat("ab", 32)}
	cases := []struct {
		state, cutPhase string
		ok              bool
	}{
		{MovePreparing, "", true}, {MoveReady, "", true},
		{MoveCutting, CutRequested, true}, {MoveCutting, CutAdmitted, false},
		{MoveLanding, "", false}, {MoveRollingBack, "", false}, {MoveReverting, "", false},
		{MoveAborting, "", false}, {"future", "", false},
	}
	for _, c := range cases {
		m := &MoveState{ID: g.ID, Incarnation: g.Incarnation, State: c.state, CutPhase: c.cutPhase}
		rec := &Record{Move: m}
		err := MoveGuardedAbort(g)(rec)
		if (err == nil) != c.ok {
			t.Fatalf("abort from %s/%s: err %v", c.state, c.cutPhase, err)
		}
	}
	// The legacy MoveAbort keeps its allowlist (P0's rule): cutting refused.
	rec := &Record{Move: &MoveState{State: MoveCutting}}
	if err := MoveAbort()(rec); !errors.Is(err, ErrMoveConflict) {
		t.Fatal("legacy abort from cutting must stay refused")
	}
}

func TestGuardedTransitionsRefuseAReplacementMove(t *testing.T) {
	now := time.Now()
	gA := MoveGuard{ID: "mv_aaaaaaaaaaaaaaaaaaaaaaaaaa", Incarnation: strings.Repeat("ab", 32)}
	// A's worker observed preparing; the operator aborted A and requested
	// B, which is preparing too.
	rec := &Record{Region: "ie", Move: &MoveState{ID: "mv_bbbbbbbbbbbbbbbbbbbbbbbbbb", Incarnation: gA.Incarnation, From: "ie", To: "uk", State: MovePreparing}}
	if err := MoveGuardedPromoteReady(gA, now)(rec); !errors.Is(err, ErrMoveConflict) || rec.Move.State != MovePreparing {
		t.Fatalf("A's round promoted B: %v %+v", err, rec.Move)
	}
	rec.Move.State = MoveAborting
	if err := MoveGuardedAbortComplete(gA, now)(rec); !errors.Is(err, ErrMoveConflict) || rec.Move == nil {
		t.Fatalf("A's abort cleared B: %v", err)
	}
}

func TestManifestReadyPathDefault(t *testing.T) {
	if (Manifest{}).ReadyPathOrDefault() != "/" {
		t.Fatal("default ready path")
	}
	if (Manifest{Moves: &MovesManifest{ReadyPath: "/healthz"}}).ReadyPathOrDefault() != "/healthz" {
		t.Fatal("declared ready path")
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `nice -n 10 go test ./internal/provision -run 'TestMoveStart|TestMoveStateLegacy|TestMoveAbortLegal|TestManifestReadyPath' -count=1`
Expected: FAIL, `undefined: MoveStart`.

- [ ] **Step 3: Write minimal implementation**

Replace the `MoveState` type and the constants block (`provision.go:907-931`) with:

```go
// MoveState is the record's move journal (move-any-app design §7.2). The
// claim carries the cross-operation serialization; this field carries one
// move's own phases, because only a move reads them. Every field after
// UpdatedAt is additive and omitempty: a v0.22 console reads the ones it
// knows and refuses to abort any state it does not (G16).
type MoveState struct {
	// ID is the move id (mv_…), Incarnation the holder incarnation the
	// claim named when the move began. Both guard every box CAS (§7.2).
	ID          string `json:"id,omitempty"`
	Incarnation string `json:"incarnation,omitempty"`
	From        string `json:"from,omitempty"`
	To          string `json:"to"`
	// Cut is "auto" or "manual" (§7.1).
	Cut         string     `json:"cut,omitempty"`
	State       string     `json:"state"`
	RequestedBy string     `json:"requested_by,omitempty"`
	RequestedAt time.Time  `json:"requested_at"`
	ReadyAt     *time.Time `json:"ready_at,omitempty"`
	UpdatedAt   time.Time  `json:"updated_at"`

	// Inputs are the versions pinned at readiness and re-checked at
	// admission (§7.3 T3, §7.4 admitted, INV-6).
	Inputs *MoveInputs `json:"inputs,omitempty"`

	CutPhase    string     `json:"cut_phase,omitempty"`
	CutAt       *time.Time `json:"cut_at,omitempty"`
	CutBudgetS  int        `json:"cut_budget_s,omitempty"`
	CutDeadline *time.Time `json:"cut_deadline,omitempty"`
	Source      *MoveSource `json:"source,omitempty"`

	FlippedAt       *time.Time   `json:"flipped_at,omitempty"`
	LandingDeadline *time.Time   `json:"landing_deadline,omitempty"`
	LandingPhase    string              `json:"landing_phase,omitempty"`
	Landing         *MoveLandingJournal `json:"landing,omitempty"`

	CommittedAt    *time.Time `json:"committed_at,omitempty"`
	OpenedAt       *time.Time `json:"opened_at,omitempty"`
	SourceParkedAt *time.Time `json:"source_parked_at,omitempty"`

	Rollback *MoveRollback `json:"rollback,omitempty"`
	Reason   string        `json:"reason,omitempty"`
}

// MoveInputs (what the target was checked against, §7.3 T3) is NOT
// defined here: it is main's internal/provision/moveinputs_contract.go
// (claim Plan 6, d649d8d4), the shared contract this journal references.

// MoveSource is what the source recorded at `stopped` (§7.4): the
// baselines every recovery compares against.
type MoveSource struct {
	Replication  string           `json:"replication,omitempty"`
	NextDue      int64            `json:"next_due,omitempty"`
	FinalTXID    uint64           `json:"final_txid,omitempty"`
	DBSHA256     string           `json:"db_sha256,omitempty"`
	Files        *MoveFilesDigest `json:"files,omitempty"`
	TimersSHA256 string           `json:"timers_sha256,omitempty"`
	Evidence     string           `json:"evidence,omitempty"`
}

type MoveFilesDigest struct {
	Plain   string `json:"plain,omitempty"`
	Sealed  string `json:"sealed,omitempty"`
	Bytes   int64  `json:"bytes,omitempty"`
	Entries int    `json:"entries,omitempty"`
}

// MoveLandingJournal is the landing's own record (§7.2 "landing"). Named
// so because MoveLanding is the state constant below.
type MoveLandingJournal struct {
	InstalledDBSHA256 string `json:"installed_db_sha256,omitempty"`
	Attempts          int    `json:"attempts,omitempty"`
}

// MoveOutcome is the terminal result the close CAS leaves on the record
// as it clears Move (index D11), so a CLI that missed the intermediate
// states still reads the outcome of the move it requested.
type MoveOutcome struct {
	ID       string    `json:"id"`
	Outcome  string    `json:"outcome"` // done | rolled_back | aborted
	At       time.Time `json:"at"`
	OfflineS float64   `json:"offline_s,omitempty"`
}

// MoveRollback is §7.8's journal.
type MoveRollback struct {
	ID              string     `json:"id,omitempty"`
	RequestedAt     *time.Time `json:"requested_at,omitempty"`
	Reason          string     `json:"reason,omitempty"`
	TargetPhase     string     `json:"target_phase,omitempty"`
	Dirty           bool       `json:"dirty,omitempty"`
	Evidence        string     `json:"evidence,omitempty"`
	SourcePhase     string     `json:"source_phase,omitempty"`
	RecoveredAt     *time.Time `json:"recovered_at,omitempty"`
	OpenedAt        *time.Time `json:"opened_at,omitempty"`
	TargetParkedAt  *time.Time `json:"target_parked_at,omitempty"`
	ReleaseDeadline *time.Time `json:"release_deadline,omitempty"`
	// RecoveryInputs are the inputs a recovery install rendered itself
	// (§7.7, J2-R2-5); never compared with Inputs.
	RecoveryInputs *MoveInputs `json:"recovery_inputs,omitempty"`
}

// Legacy reports a move journal written before ids existed (a v0.22
// console). No transition but abort accepts it (Review Focus 1).
func (m *MoveState) Legacy() bool { return m != nil && m.ID == "" }

// The move states. There is no "done" state: the close CAS clears Move.
const (
	MovePreparing   = "preparing"
	MoveReady       = "ready"
	MoveCutting     = "cutting"
	MoveReverting   = "reverting"
	MoveAborting    = "aborting"
	MoveLanding     = "landing"
	MoveCommitted   = "committed"
	MoveRollingBack = "rolling_back"
	MoveStuck       = "stuck"
)

// Cut phases (§7.4), landing phases (§7.6), reverting phases (§7.4) and
// rollback phases (§7.8). Each is written before its side effects.
const (
	CutRequested = "requested"
	CutAdmitted  = "admitted"
	CutStopping  = "stopping"
	CutStopped   = "stopped"
	CutStaged    = "staged"
	CutArchived  = "archived"
	CutFlipped   = "flipped"

	LandChecking   = "checking"
	LandParking    = "parking"
	LandBuilding   = "building"
	LandPublished  = "published"
	LandLocal      = "local"
	LandConfigured = "configured"
	LandRestored   = "restored"
	LandProbing    = "probing"
	LandProbed     = "probed"

	RevEvidence = "evidence"
	RevVerify   = "verify"
	RevProbing  = "probing"
	RevProbed   = "probed"
	RevOpened   = "opened"

	RbTargetReleasing = "releasing"
	RbTargetReleased  = "released"
	RbTargetReturning = "returning"
	RbTargetReturned  = "returned"
	RbTargetCleaning  = "cleaning"
	RbTargetCleaned   = "cleaned"

	RbSourceWaiting   = "waiting"
	RbSourceClaimed   = "claimed"
	RbSourceRestoring = "restoring"
	RbSourceVerified  = "verified"
	RbSourceParking   = "parking"
	RbSourceBuilding  = "building"
	RbSourcePublished = "published"
	RbSourceLocal     = "local"
	RbSourceConfigured = "configured"
	RbSourceRestored  = "restored"
	RbSourceProbing   = "probing"
	RbSourceProbed    = "probed"
	RbSourceRecovered = "recovered"
	RbSourceOpened    = "opened"
)
```

Add beside `MoveRequest` (which stays for the legacy path):

```go
// MoveStart is what the request door decided (§7.1, §7.2): the id it
// minted, the incarnation the claim CAS named, the cut mode and who asked.
type MoveStart struct {
	ID, Incarnation, From, To, Cut, By string
	Now                                time.Time
}

// MoveStartTransition starts a move. Refused when one is in flight, when
// the target is the current region, for a replica (a replica never gets a
// route on a platform box, G14), and for any malformed start: a move
// without an id has no journal to run.
func MoveStartTransition(p MoveStart) func(*Record) error {
	return func(rec *Record) error {
		if rec.Move != nil {
			return fmt.Errorf("%w: a move to %s is already %s", ErrMoveConflict, rec.Move.To, rec.Move.State)
		}
		if !moveIDShape.MatchString(p.ID) || len(p.Incarnation) != 64 || (p.Cut != "auto" && p.Cut != "manual") || p.Now.IsZero() {
			return fmt.Errorf("%w: malformed move start", ErrMoveConflict)
		}
		if rec.Region == p.To || p.From != rec.Region {
			return fmt.Errorf("%w: the instance is already in %s", ErrMoveConflict, rec.Region)
		}
		if rec.Role != "" {
			return fmt.Errorf("%w: a %s does not move. delete it and create one in the new region", ErrMoveConflict, rec.Role)
		}
		rec.Move = &MoveState{ID: p.ID, Incarnation: p.Incarnation, From: p.From, To: p.To, Cut: p.Cut, State: MovePreparing, RequestedBy: p.By, RequestedAt: p.Now.UTC()}
		return nil
	}
}

var moveIDShape = regexp.MustCompile(`^mv_[a-z2-7]{26}$`)
```

**The legacy transitions stay exactly as they are** (Task 0's rule): `MoveRequest`, `MovePromoteReady`, `MoveMarkCutting`, `MoveAbort`, `MoveAbortComplete` and `MoveComplete` keep their names, bodies and `provision_test.go` tests (`provision_test.go:916-1005` call them); the legacy worker and door use them while the switch is off. **The new path is guarded by op identity from its first transition** (round-3 finding 7): every new transition takes a `MoveGuard`:

```go
// MoveGuard is what every Phase 1 transition carries (§7.2): the move id
// and the holder incarnation. A write whose guard does not match the
// record's move is a late write for another move or another incarnation
// and is refused, so a delayed round for move A can never advance a
// replacement move B that happens to be in the same state.
type MoveGuard struct{ ID, Incarnation string }

func (g MoveGuard) check(rec *Record) error {
	if rec.Move == nil || rec.Move.Legacy() {
		return fmt.Errorf("%w: no journaled move in flight", ErrMoveConflict)
	}
	if rec.Move.ID != g.ID || rec.Move.Incarnation != g.Incarnation {
		return fmt.Errorf("%w: the record's move is %s for incarnation %s", ErrMoveConflict, rec.Move.ID, rec.Move.Incarnation)
	}
	return nil
}

// MoveGuardedPromoteReady is the new worker's preparing → ready.
func MoveGuardedPromoteReady(g MoveGuard, now time.Time) func(*Record) error {
	return func(rec *Record) error {
		if err := g.check(rec); err != nil {
			return err
		}
		return MovePromoteReady(now)(rec)
	}
}

// MoveGuardedCut is the cut's entry (the console's cut door, or the source
// for cut == "auto"): ready → cutting/requested.
func MoveGuardedCut(g MoveGuard) func(*Record) error {
	return func(rec *Record) error {
		if err := g.check(rec); err != nil {
			return err
		}
		if rec.Move.State != MoveReady {
			return fmt.Errorf("%w: cut is only legal from ready", ErrMoveConflict)
		}
		rec.Move.State, rec.Move.CutPhase = MoveCutting, CutRequested
		return nil
	}
}

// MoveGuardedAbort: legal in preparing, ready and cutting/requested (§7.11).
func MoveGuardedAbort(g MoveGuard) func(*Record) error {
	return func(rec *Record) error {
		if err := g.check(rec); err != nil {
			return err
		}
		switch rec.Move.State {
		case MovePreparing, MoveReady:
		case MoveCutting:
			if rec.Move.CutPhase != CutRequested {
				return fmt.Errorf("%w: past the point of no return. the cut completes forward or moves back on its own", ErrMoveConflict)
			}
		case MoveAborting:
			return fmt.Errorf("%w: already aborting", ErrMoveConflict)
		default:
			return fmt.Errorf("%w: a move in state %q cannot be aborted", ErrMoveConflict, rec.Move.State)
		}
		rec.Move.State = MoveAborting
		return nil
	}
}

// MoveGuardedAbortComplete clears an aborting move and records the outcome.
func MoveGuardedAbortComplete(g MoveGuard, now time.Time) func(*Record) error {
	return func(rec *Record) error {
		if err := g.check(rec); err != nil {
			return err
		}
		if rec.Move.State != MoveAborting {
			return fmt.Errorf("%w: abort-complete is only legal from aborting", ErrMoveConflict)
		}
		rec.LastMove = &MoveOutcome{ID: g.ID, Outcome: "aborted", At: now.UTC()}
		rec.Move = nil
		return nil
	}
}
```

Plan 2's cut-phase transitions build on this `MoveGuard` (Plan 2 Task 1 no longer defines it). Test `TestGuardedTransitionsRefuseAReplacementMove`: move A is observed; the record's move is replaced by B (same state `preparing`, another id); `MoveGuardedPromoteReady(gA, now)` is `ErrMoveConflict` and B is untouched; `MoveGuardedAbortComplete` likewise. Add to `Manifest`:

```go
	// Moves is the app's move declaration (move-any-app design §7.3 S1):
	// the readiness path a probe requests. Absent means "/".
	Moves *MovesManifest `json:"moves,omitempty"`
}

type MovesManifest struct {
	ReadyPath string `json:"ready_path,omitempty"`
}

// ReadyPathOrDefault is the probe's path (§7.7).
func (m Manifest) ReadyPathOrDefault() string {
	if m.Moves != nil && m.Moves.ReadyPath != "" {
		return m.Moves.ReadyPath
	}
	return "/"
}
```

Add `"regexp"` to the imports. Nothing else changes in this task: the console's door, the worker and every existing test (`provision_test.go`, `movespass_test.go`, `apiinstancemove_test.go`) keep calling `MoveRequest`, `MoveComplete` and the rest, because the legacy path stays reachable while the switch is off (Task 0). The new transitions get their own tests here; the new door is Task 4's and the new worker Task 14's, each beside the legacy code under the switch.

- [ ] **Step 4: Run tests to verify they pass**

Run: `nice -n 10 go test ./internal/provision ./internal/console ./internal/host -count=1 -p 1`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/provision internal/console internal/host
git commit -m "provision: the move journal of spec §7.2; MoveStart beside MoveRequest, guarded transitions beside the legacy ones

The legacy transitions, their tests and the staging-wins cut tests are untouched (index D13).

Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>"
```

---

### Task 3: `hostclaim.BeginMove` and `Touch`

**Files:**
- Create: `internal/hostclaim/move.go`
- Test: `internal/hostclaim/move_test.go`

**Interfaces:**
- Consumes: `hostclaim.StartGuard`, `RequireOp`, `KindServing`, `KindMoving`, `Op`, `Touched`, `ErrWrongState`, `ErrMalformed`.
- Produces: `hostclaim.BeginMove(opID, by, sourceBox, targetBox, targetRegion string, now time.Time) func(*Claim) error`; `hostclaim.Touch(opID string, regions, boxes []string) func(*Claim) error`; `hostclaim.RequireMoveOp(opID, kind, phase string) func(*Claim) error`; phase constants `PhaseMoving = ""`, `PhaseSealed = "sealed"`; `hostclaim.ReleaseMove(opID, execBox string) func(*Claim) error` (K8, in this plan so the interim abort can release: legal from `moving` with phase `""` or `"aborting"` when no obligation under the op remains, sets `Op = Op{Kind: KindServing, Exec: execBox, Journal: map[string]string{"released_move": opID}}`: the serving op remembers which move released it, **operation-bound completion evidence** for the interim abort's crash boundary (round-5 finding 10; `Claim.Validate` accepts an op journal on any kind, `claim.go:90`; if it does not for `serving`, widen it in this task); `hostclaim.RequireReleasedMove(opID string) func(*Claim) error` (nil when the claim is `serving` and `Op.Journal["released_move"] == opID`, else main's `ErrStaleOp`, `ops.go:9`), the replay rule Task 14 uses; `TestReleaseMoveLeavesEvidence` (after `ReleaseMove`, `RequireReleasedMove(id)` holds and `RequireReleasedMove(other)` does not; a plain serving claim satisfies neither); Plan 4 Task 2 widens it to `landing/committed`, `restoring/opened`, `reverting/opened`). Test `TestReleaseMoveFromMovingNeedsNoChores` beside the two below.

- [ ] **Step 1: Write the failing test**

```go
package hostclaim

import (
	"errors"
	"testing"
	"time"
)

// movingTestClaim is this file's fixture (delete_test.go already defines
// servingClaim(t, ctx, s) with another shape). It is a VALID claim: the
// holder's key, incarnation and location follow the grammar Validate
// enforces (claim.go:236-247: the key is this host's, the incarnation is
// Incarnation(account, app, host, createdAt), the location is exactly
// "instances/<host>/<inc>" with no trailing slash; the key is the record
// key grammar create_test.go:14 uses, which holderKeyMatches checks), and
// the fixture asserts Validate() so it can never drift from the real
// grammar (round-4 findings 4 and 9; round-5 finding 1: no undefined
// helper).
func movingTestClaim(t *testing.T) *Claim {
	t.Helper()
	created := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	inc, err := Incarnation("bab", "app", "a.go.example.com", created)
	if err != nil {
		t.Fatal(err)
	}
	c := &Claim{V: 1, Host: "a.go.example.com", Gen: 3,
		Holder: &Holder{Family: "instance", Key: "apps/bab/app/instances/a.go.example.com.json", Account: "bab", App: "app", Incarnation: inc, CreatedAt: created, Location: "instances/a.go.example.com/" + inc, Stamp: 3},
		Op:     Op{Kind: KindServing, Exec: "ie-box"},
		Touched: Touched{Complete: true, Regions: []string{"ie"}, Boxes: []string{"ie-box"}}}
	if err := c.Validate(); err != nil {
		t.Fatalf("fixture must validate: %v", err)
	}
	return c
}

func TestBeginMoveFromServingOnly(t *testing.T) {
	now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	c := movingTestClaim(t)
	if err := BeginMove("mv_abcdefghijklmnopqrstuvwxyz", "ops", "ie-box", "uk-box", "uk", now)(c); err != nil {
		t.Fatal(err)
	}
	if c.Op.Kind != KindMoving || c.Op.ID != "mv_abcdefghijklmnopqrstuvwxyz" || c.Op.Exec != "ie-box" || c.Op.By != "ops" || !c.Op.StartedAt.Equal(now) || len(c.Op.Participants) != 2 || c.Op.Participants[0] != "ie-box" || c.Op.Participants[1] != "uk-box" || c.Op.Intent["to"] != "uk" {
		t.Fatalf("op after BeginMove: %+v", c.Op)
	}
	// K12: nothing is touched yet; the source adds the region before its
	// first staging round.
	if len(c.Touched.Regions) != 1 {
		t.Fatalf("touched grew at BeginMove: %+v", c.Touched)
	}
	// Not from serving.
	if err := BeginMove("mv_bcdefghijklmnopqrstuvwxyza", "ops", "ie-box", "uk-box", "uk", now)(c); !errors.Is(err, ErrWrongState) {
		t.Fatalf("second move: %v", err)
	}
	// exec must be the source.
	d := movingTestClaim(t)
	if err := BeginMove("mv_abcdefghijklmnopqrstuvwxyz", "ops", "us-box", "uk-box", "uk", now)(d); !errors.Is(err, ErrWrongState) {
		t.Fatalf("source not exec: %v", err)
	}
	// A pending chore in the target region refuses (CC11).
	e := movingTestClaim(t)
	e.Obligations = []Obligation{{ID: "o1", Op: "x", Kind: "park-replica", Region: "uk", Retirement: "r", Owner: "region:uk"}}
	if err := BeginMove("mv_abcdefghijklmnopqrstuvwxyz", "ops", "ie-box", "uk-box", "uk", now)(e); !errors.Is(err, ErrPendingChore) {
		t.Fatalf("pending chore: %v", err)
	}
}

func TestTouchAppendsOnceUnderTheOp(t *testing.T) {
	c := movingTestClaim(t)
	_ = BeginMove("mv_abcdefghijklmnopqrstuvwxyz", "ops", "ie-box", "uk-box", "uk", time.Now())(c)
	if err := Touch("mv_abcdefghijklmnopqrstuvwxyz", []string{"uk"}, nil)(c); err != nil {
		t.Fatal(err)
	}
	if err := Touch("mv_abcdefghijklmnopqrstuvwxyz", []string{"uk"}, []string{"uk-box"})(c); err != nil {
		t.Fatal(err)
	}
	if len(c.Touched.Regions) != 2 || len(c.Touched.Boxes) != 2 || c.Touched.Boxes[1] != "uk-box" {
		t.Fatalf("touched: %+v", c.Touched)
	}
	if err := Touch("mv_other0000000000000000000000", []string{"se"}, nil)(c); !errors.Is(err, ErrStaleOp) {
		t.Fatalf("touch under another op: %v", err)
	}
	if err := RequireMoveOp("mv_abcdefghijklmnopqrstuvwxyz", KindMoving, "")(c); err != nil {
		t.Fatal(err)
	}
	if err := RequireMoveOp("mv_abcdefghijklmnopqrstuvwxyz", KindLanding, "")(c); !errors.Is(err, ErrWrongState) {
		t.Fatalf("wrong kind: %v", err)
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `nice -n 10 go test ./internal/hostclaim -run 'TestBeginMove|TestTouch' -count=1`
Expected: FAIL, `undefined: BeginMove`.

- [ ] **Step 3: Write minimal implementation**

```go
package hostclaim

import (
	"fmt"
	"time"
)

// Move phases on the claim's op (moves spec §7.5, §19.1). The record
// carries the detailed journal; the claim carries only what the flip,
// the commit and a rollback compare.
const (
	PhaseMoving = ""       // moving, before the seal
	PhaseSealed = "sealed" // moving, after the cut's staged phase
)

// BeginMove is K2: the request door CASes serving → moving, with the move
// id, both participants and exec = the source box. The source must already
// be the executor; nothing moves exec here. Touched is not widened: K12
// has every write site add its own region or box first (Touch).
func BeginMove(opID, by, sourceBox, targetBox, targetRegion string, now time.Time) func(*Claim) error {
	return func(c *Claim) error {
		if err := StartGuard(c, []string{targetRegion}, []string{targetBox}); err != nil {
			return err
		}
		if opID == "" || sourceBox == "" || targetBox == "" || targetRegion == "" {
			return fmt.Errorf("%w: a move needs an op id, two boxes and a target region", ErrMalformed)
		}
		if c.Op.Exec != sourceBox {
			return fmt.Errorf("%w: exec is %q, the move's source is %q", ErrWrongState, c.Op.Exec, sourceBox)
		}
		c.Op = Op{Kind: KindMoving, ID: opID, Phase: PhaseMoving, By: by, StartedAt: now.UTC(), Exec: sourceBox,
			Participants: []string{sourceBox, targetBox},
			Intent:       map[string]string{"to": targetRegion, "source": sourceBox, "target": targetBox}}
		return nil
	}
}

// Touch is K12: a write site adds its region or box to touched before its
// first write there, under the op it serves. Idempotent.
func Touch(opID string, regions, boxes []string) func(*Claim) error {
	return func(c *Claim) error {
		if err := RequireOp(opID)(c); err != nil {
			return err
		}
		c.Touched.Regions = union(c.Touched.Regions, regions)
		c.Touched.Boxes = union(c.Touched.Boxes, boxes)
		return nil
	}
}

// RequireMoveOp is K5's revalidation in one closure: op id, kind and phase
// must be what the step expects.
func RequireMoveOp(opID, kind, phase string) func(*Claim) error {
	return func(c *Claim) error {
		if err := RequireOp(opID)(c); err != nil {
			return err
		}
		if c.Op.Kind != kind || c.Op.Phase != phase {
			return fmt.Errorf("%w: op is %s/%q, step expects %s/%q", ErrWrongState, c.Op.Kind, c.Op.Phase, kind, phase)
		}
		return nil
	}
}
```

- [ ] **Step 4: Run test to verify it passes**

Run: `nice -n 10 go test ./internal/hostclaim -count=1`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/hostclaim/move.go internal/hostclaim/move_test.go
git commit -m "hostclaim: BeginMove and Touch (moves K2, K12)

Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>"
```

---

### Task 4: The request door: operator-only, refusals, the claim CAS

**Files:**
- Create: `internal/boxid/boxidtest/boxidtest.go` (the exported form of `boxid_test.go`'s `newSigner`/`record`/`verifier`: `boxidtest.NewSigner(t) *Signer`, `(*Signer).Record(t, box, account, region, instance) (boxid.Record, []byte)`, `(*Signer).Certs() map[string]*x509.Certificate`; **`boxid_test.go` is left exactly as it is**: it is `package boxid`, and importing `boxidtest`, which imports `boxid`, would be an import cycle (round-6 finding 2); `boxidtest` is a 40-line exported twin of that file's signer, the duplication accepted), `internal/console/boxselect.go` (`selectMoveBoxes`, `verifiedBoxes`), `internal/console/boxselect_test.go`
- Modify: `internal/console/server.go` (`Config.AWSAccount`, `Server.boxCerts` loaded from `boxid.EmbeddedCerts()` at construction), `cmd/console/main.go` (`AWSAccount: os.Getenv("CARLOS_AWS_ACCOUNT")`)
- Modify: `internal/console/apiinstancemove.go` (whole `handleAPIInstanceMoveRequest`, `moveGate`, new `moveOperatorGate`), `internal/console/authcli.go:633-636` (routes)
- Test: `internal/console/apiinstancemove_test.go` (extend `TestAPIInstanceMoveVerbs`; add `TestMoveDoorRefusesWithoutClaimWrite`, `TestMoveMutationsAreOperatorOnly`)

**Interfaces:**
- Consumes: `hostclaim.Read`, `hostclaim.Update`, `hostclaim.BeginMove`, `hostclaim.Incarnation`, `moves.NewMoveID`, `s.store.IsOperator`, `s.store.CLITokenAddress`, `provision.GetManifest` (regions and `PrivateStorage`), `s.cfg.MovesEnabled` (Task 0), `eligibleBoxes` and `chooseBox` (`boxchoice.go`). This task creates `internal/moves/floor.go` with the one constant `const ProtocolVersion = 1` and adds `MovesProtocol int \`json:"moves_protocol"\`` to the console's edges struct in `instancesplacement.go`; Task 13 fills the file (the floor object, the box's writer, the activation refusal).
- Produces: `(s *Server) moveOperatorGate(w, r) (acct *Account, app, host string, rec *provision.Record, addr string, ok bool)`; the door's refusal sentences (copy ids below).

The door's order (§7.1, K2): `moveGate` (class rails), operator (`IsOperator`, 404 otherwise), body, region validity and `placements`, the manifest's `regions` when non-empty (the manifest read fails closed, 503), a home with replicas (`len(rec.Replicas) > 0`), private storage (the instance's store binding, `objstore.GetIn` under `provision.InstanceStoreEnv(rec)`; the refusal is M-C17; a read error is 503), the fleet: `selectMoveBoxes` (the live snapshot, verified identities, exactly one eligible box in each of the two regions, the floor; M-C21 for a second box; 400 for a region with none), then the claim: `hostclaim.Read`; absent or `Holder == nil` → 409 "the instance has no host claim yet. it is adopted on its next reconcile pass"; holder incarnation ≠ `hostclaim.Incarnation(acct, app, host, rec.CreatedAt)` → 409; `Op.Kind != KindServing` → 409 naming the kind; `Op.Exec != sel.Source` → 409 "the source box <exec> is not the eligible box of <from>" (§7.1 binds the source to the claim's executor, round-5 finding 7); `hostclaim.Update(ctx, s.cfg.Releases, obs, hostclaim.BeginMove(id, addr, obs.Claim.Op.Exec, targetBox, to, now))`; then `provision.SetRecordMove(... MoveStartTransition ...)`. If the record write fails after the claim CAS, the door answers 502 and logs; the console pass of Plan 5 Task 7 finds a `moving` claim with no record move and releases it (noted there).

Copy for the gate (all pending review, Plan 6 Task 7): M-C17 "<host> uses private storage. Instances with private storage cannot move yet."; new strings "a home with replicas does not move. remove its replicas first", "region <to> is not one of this app's regions: <list>", "the instance has no host claim yet. it is adopted on its next reconcile pass", "the instance is under a <kind> operation. wait for it to finish".

- [ ] **Step 1: Write the failing tests**

Add to `apiinstancemove_test.go`:

```go
// Mutations are operator-only (§12, codex 11); the Instance-role token
// keeps the status GET only (M18).
func TestMoveMutationsAreOperatorOnly(t *testing.T) {
	fx, token := instanceFixture(t, "code-inst-move-op")
	m := titoManifest()
	m.Regions = nil
	m.Pool = ""
	enableInstances(t, fx, "titogo", m)
	u := instancesURL(fx, "bab", "titogo")
	if code, _, out := rawReq(t, http.MethodPost, u, token, `{"host":"acme.go.tito.io","region":"ie"}`); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, out)
	}
	moveURL := u + "/acme.go.tito.io/move"
	// token is a member's CLI token, not an operator's: every mutation is
	// the family's 404; the GET still answers.
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, moveURL, `{"region":"uk"}`},
		{http.MethodPost, moveURL + "/cut", ""},
		{http.MethodDelete, moveURL, ""},
		{http.MethodPost, moveURL + "/resolve", `{"retry":true}`},
	} {
		if code, _, _ := rawReq(t, c.method, c.path, token, c.body); code != http.StatusNotFound {
			t.Fatalf("%s %s as a member = %d, want 404", c.method, c.path, code)
		}
	}
	if code, _, out := rawReq(t, http.MethodGet, moveURL, token, ""); code != http.StatusOK || !strings.Contains(out, `"state":"none"`) {
		t.Fatalf("status as a member = %d %s", code, out)
	}
}

// Review Focus 4: a refused request writes no claim.
func TestMoveDoorRefusesWithoutClaimWrite(t *testing.T) {
	fx, token := operatorInstanceFixture(t, "code-inst-move-ref") // instanceFixture plus fx.makeOperator(token's address)
	m := titoManifest()
	m.Regions = []string{"ie", "uk"}
	m.Pool = ""
	enableInstances(t, fx, "titogo", m)
	u := instancesURL(fx, "bab", "titogo")
	if code, _, out := rawReq(t, http.MethodPost, u, token, `{"host":"acme.go.tito.io","region":"ie"}`); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, out)
	}
	put := func(key, body string) {
		t.Helper()
		if _, err := fx.rel.Put(context.Background(), key, []byte(body), ""); err != nil {
			t.Fatal(err)
		}
	}
	// A production-shaped fleet (round-5 finding 6): selectMoveBoxes needs
	// a COMPLETE live snapshot and verified identities, so every box gets
	// an edges file with every eligibility field, a fresh status snapshot
	// and a signed boxid record; the claimless case below then reaches its
	// claim refusal instead of an incomplete-fleet 409.
	put("control/moves-protocol.json", `{"min":1,"min_release":"v0.23.0"}`)
	fleetFixture(t, fx,
		fleetBox{Box: "ie-box", Placement: "ie", AWS: "eu-west-1", EIP: "1.2.3.3", Bucket: "data-ie"},
		fleetBox{Box: "uk-box", Placement: "uk", AWS: "eu-west-2", EIP: "1.2.3.4", Bucket: "data-uk"},
		fleetBox{Box: "se-box", Placement: "se", AWS: "eu-north-1", EIP: "1.2.3.5", Bucket: "data-se"})
	moveURL := u + "/acme.go.tito.io/move"
	claimKey := "control/hosts/acme.go.tito.io.json"
	// No claim yet → 409, no claim written.
	if code, _, out := rawReq(t, http.MethodPost, moveURL, token, `{"region":"uk"}`); code != http.StatusConflict || !strings.Contains(out, "no host claim") {
		t.Fatalf("claimless = %d %s", code, out)
	}
	if _, _, err := fx.rel.Get(context.Background(), claimKey); err == nil {
		t.Fatal("a refused request wrote a claim")
	}
	// A serving claim for this incarnation.
	rec, err := provision.GetRecord(context.Background(), fx.rel, "bab", "titogo", "acme.go.tito.io")
	if err != nil {
		t.Fatal(err)
	}
	inc, _ := hostclaim.Incarnation("bab", "titogo", "acme.go.tito.io", rec.CreatedAt)
	writeServingClaim(t, fx.rel, "acme.go.tito.io", inc, rec.CreatedAt, "ie-box", "ie") // test helper: hostclaim.Update on an absent Observed writing a serving claim with Holder{Family:"instance", Key: provision.RecordKey(...), Account, App, Incarnation, CreatedAt, Location: "instances/<host>/<inc>", Stamp: 1}, Op{Kind: KindServing, Exec: box}, Touched{Complete: true, Regions: []string{region}, Boxes: []string{box}}; no trailing slash (Claim.Validate, claim.go:245), and the helper fails the test on any error from Update, which validates what it writes (store.go:98), so an invalid fixture dies here and not in the door
	before, _, _ := fx.rel.Get(context.Background(), claimKey)
	// Current region → refused; outside regions → refused; neither writes.
	for _, body := range []string{`{"region":"ie"}`, `{"region":"se"}`} {
		code, _, out := rawReq(t, http.MethodPost, moveURL, token, body)
		if code != http.StatusBadRequest && code != http.StatusConflict {
			t.Fatalf("%s = %d %s", body, code, out)
		}
		after, _, _ := fx.rel.Get(context.Background(), claimKey)
		if string(after) != string(before) {
			t.Fatalf("%s wrote the claim", body)
		}
	}
	// The real thing: claim goes moving with the id the record carries.
	code, _, out := rawReq(t, http.MethodPost, moveURL, token, `{"region":"uk","cut":"manual"}`)
	if code != http.StatusAccepted {
		t.Fatalf("request = %d %s", code, out)
	}
	rec, _ = provision.GetRecord(context.Background(), fx.rel, "bab", "titogo", "acme.go.tito.io")
	obs, err := hostclaim.Read(context.Background(), fx.rel, "acme.go.tito.io")
	if err != nil || obs.Claim.Op.Kind != hostclaim.KindMoving || obs.Claim.Op.ID != rec.Move.ID || obs.Claim.Op.Exec != "ie-box" || rec.Move.Cut != "manual" || rec.Move.Incarnation != inc {
		t.Fatalf("claim %+v record %+v err %v", obs.Claim.Op, rec.Move, err)
	}
	// A second request: the claim is not serving → 409 naming the kind.
	if code, _, out := rawReq(t, http.MethodPost, moveURL, token, `{"region":"uk"}`); code != http.StatusConflict {
		t.Fatalf("second request = %d %s", code, out)
	}
}
```

`operatorInstanceFixture` and `writeServingClaim` are test helpers added to `apiinstancemove_test.go`; `operatorInstanceFixture` calls `instanceFixture` then marks the token's address an operator with `fx.st.SetOperator(addr, true)` (`store.go:1952`, the call `alertwatch_test.go:52` and `account_test.go:250` already make), where `addr` is the address `instanceFixture` signed the token for. `fleetFixture(t, fx, boxes ...fleetBox)` (in `boxselect_test.go`, shared by the door tests and the selector test) makes the fleet production-shaped: it generates a secrets key pair and sets `fx.srv.cfg.SecretsPub`, sets `fx.srv.cfg.AWSAccount = "111122223333"` and `fx.srv.boxCerts = signer.Certs()` from `boxidtest.NewSigner(t)`, and for each box writes (1) the edges file `control/edges/<box>.json` with `v`, `box`, `box_id` (= box), `eip`, `region` (the AWS region), `placement`, `data_bucket`, `data_bucket_region`, `hibernation_configured: true`, `serves_shared_pool: true`, `accepts_inbound: true`, `secrets_key_fp` (the pair's fingerprint), `capabilities: ["region-ha-1"]`, `hosts: {}`, `moves_protocol: 1`, `moves_floor_min_release` (the published floor's, unless `FloorUnarmed`), `prev_release: "none"` and `prev_allowed_for` (both overridable per box); (2) a fresh status snapshot through `status.WriteBox(ctx, fx.rel, status.Box{Label: box, GeneratedAt: now})` (`accountfleet_test.go:34` makes the same call), which is what `readLiveEdgesSnapshot` joins on; (3) the signed identity record `signer.Record(t, box, "111122223333", aws, box)` written with `boxid.Publish`. `fleetBox{Box, Placement, AWS, EIP, Bucket, PrevRelease, PrevAllowedFor string; Unverified, Stale, FloorUnarmed bool}`: `Unverified` skips the identity record, `Stale` writes an old snapshot, `FloorUnarmed` omits `moves_floor_min_release`.

`TestAPIInstanceMoveVerbs` stays as it is (the legacy door, switch off). Add `TestAPIInstanceMoveVerbsPhase1` with `fx.srv.cfg.MovesEnabled = true`, `operatorInstanceFixture`, the `moves_protocol` field on its edges file and a serving claim written before the first request; it mirrors the legacy test's matrix with the new rules: a second request while in flight is 409; abort from `cutting/requested` is **202** (the guarded abort allows it, Task 2); after an abort completes the test releases the claim (`hostclaim.Update(ReleaseMove(id, "ie-box"))`, Task 3) before the next request, because a request against a `moving` claim is 409 by design.

- [ ] **Step 2: Run tests to verify they fail**

Run: `nice -n 10 go test ./internal/console -run 'TestMoveMutationsAreOperatorOnly|TestMoveDoorRefusesWithoutClaimWrite|TestAPIInstanceMoveVerbs' -count=1`
Expected: FAIL (mutations answer 202 for a member; no claim CAS).

- [ ] **Step 3: Write minimal implementation**

In `apiinstancemove.go`:

```go
// moveOperatorGate is moveGate for the mutations (§12): the caller must be
// an operator, else the family's byte-identical 404. Instance-role tokens
// keep the status GET only (M18): the member-minted token path
// (apiinstances.go:1554) can no longer move anything (codex 11).
func (s *Server) moveOperatorGate(w http.ResponseWriter, r *http.Request) (acct *Account, app, host string, rec *provision.Record, addr string, ok bool) {
	acct, app, host, rec, gok := s.moveGate(w, r)
	if !gok {
		return nil, "", "", nil, "", false
	}
	addr, ok = s.store.CLITokenAddress(bearer(r), time.Now())
	if !ok {
		http.NotFound(w, r)
		return nil, "", "", nil, "", false
	}
	isOp, err := s.store.IsOperator(addr)
	if err != nil {
		log.Printf("console: api instance move: is-operator %s: %v", addr, err)
		http.NotFound(w, r)
		return nil, "", "", nil, "", false
	}
	if !isOp {
		http.NotFound(w, r)
		return nil, "", "", nil, "", false
	}
	return acct, app, host, rec, addr, true
}
```

`handleAPIInstanceMoveRequest`:

```go
func (s *Server) handleAPIInstanceMoveRequest(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.MovesEnabled { // Task 0: off = today's door, byte for byte
		s.legacyHandleAPIInstanceMoveRequest(w, r)
		return
	}
	acct, app, host, rec, addr, ok := s.moveOperatorGate(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if rec.Role != "" {
		jsonError(w, http.StatusBadRequest, "a replica does not move. delete it and create one in the new region")
		return
	}
	if len(rec.Replicas) > 0 {
		jsonError(w, http.StatusBadRequest, "a home with replicas does not move. remove its replicas first")
		return
	}
	var req struct {
		Region string `json:"region"`
		Cut    string `json:"cut"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	cut := req.Cut
	if cut == "" {
		cut = "auto"
	}
	if cut != "auto" && cut != "manual" {
		jsonError(w, http.StatusBadRequest, `cut must be "auto" or "manual"`)
		return
	}
	region := strings.TrimSpace(req.Region)
	to := s.homeRegionIn(region)
	if region == "" || !provision.ValidRegion(to) {
		jsonError(w, http.StatusBadRequest, "invalid region")
		return
	}
	if to == "" {
		jsonError(w, http.StatusBadRequest, "moves to the home region are not supported yet. the home publishes no staging lane")
		return
	}
	if to == rec.Region {
		jsonError(w, http.StatusConflict, "the instance is already in "+s.homeRegionOut(to))
		return
	}
	// Both policy reads fail CLOSED (round-4 finding 13): an unreadable
	// manifest or store record is a 503, never a pass.
	m, err := provision.GetManifest(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		jsonError(w, http.StatusServiceUnavailable, "could not read the app's instances manifest. try again")
		return
	}
	if m != nil && len(m.Regions) > 0 && !slices.Contains(m.Regions, to) {
		jsonError(w, http.StatusBadRequest, "region "+s.homeRegionOut(to)+" is not one of this app's regions: "+strings.Join(m.Regions, ", "))
		return
	}
	// Private storage is the instance's BINDING, not the app's create-time
	// policy: the create door stamps a store per instance under its
	// environment name, or its slug when it has none (apiinstances.go:
	// 1074-1079), and turning the policy off later removes no store.
	if store, _, err := objstore.GetIn(ctx, s.cfg.Releases, acct.Sqid, app, provision.InstanceStoreEnv(rec)); err != nil {
		jsonError(w, http.StatusServiceUnavailable, "could not read this instance's storage binding. try again")
		return
	} else if store != nil {
		jsonError(w, http.StatusBadRequest, host+" uses private storage. Instances with private storage cannot move yet.")
		return
	}
	caps, published := placements(ctx, s.cfg.Releases)
	if !published {
		jsonError(w, http.StatusBadRequest, "this deployment publishes no armed regions. nothing to move to")
		return
	}
	if !caps[to].Reachable || !caps[to].Staging {
		jsonError(w, http.StatusBadRequest, "region "+to+" cannot take a move in this deployment. it publishes no staging bucket. Regions that can: "+stagingCodes(caps))
		return
	}
	sel, err := s.selectMoveBoxes(ctx, to, rec.Region, app)
	if err != nil {
		jsonError(w, http.StatusConflict, "the fleet's edges files could not all be read. try again")
		return
	}
	// Phase 1 is for one-box regions (spec rev 7.20 §7.1, index D15): a
	// region with more than one eligible box, on either side, is refused.
	if sel.Many != "" {
		jsonError(w, http.StatusBadRequest, s.homeRegionOut(sel.Many)+" has more than one box. Moves between regions with several boxes are not supported yet.")
		return
	}
	if sel.Target == "" {
		jsonError(w, http.StatusBadRequest, "no box in "+to+" publishes an edges file yet")
		return
	}
	if sel.Source == "" {
		jsonError(w, http.StatusBadRequest, "no eligible box in "+s.homeRegionOut(rec.Region)+" publishes an edges file")
		return
	}
	targetBox := sel.Target
	if !sel.FloorOK {
		jsonError(w, http.StatusConflict, "a box in "+rec.Region+" or "+to+" is below the moves protocol floor. roll the platform first")
		return
	}
	inc, err := hostclaim.Incarnation(acct.Sqid, app, host, rec.CreatedAt)
	if err != nil {
		jsonError(w, http.StatusBadRequest, "the record's identity is malformed")
		return
	}
	obs, err := hostclaim.Read(ctx, s.cfg.Releases, host)
	if err != nil {
		log.Printf("console: api instance move %s: claim read: %v", host, err)
		jsonError(w, http.StatusBadGateway, "could not read the host claim")
		return
	}
	if obs.Absent || obs.Claim.Holder == nil {
		jsonError(w, http.StatusConflict, "the instance has no host claim yet. it is adopted on its next reconcile pass")
		return
	}
	if obs.Claim.Holder.Incarnation != inc {
		jsonError(w, http.StatusConflict, "the host claim names another incarnation of this instance")
		return
	}
	if obs.Claim.Op.Kind != hostclaim.KindServing {
		jsonError(w, http.StatusConflict, "the instance is under a "+obs.Claim.Op.Kind+" operation. wait for it to finish")
		return
	}
	id, err := moves.NewMoveID(rand.Reader)
	if err != nil {
		jsonError(w, http.StatusBadGateway, "could not mint a move id")
		return
	}
	now := time.Now()
	if _, err := hostclaim.Update(ctx, s.cfg.Releases, obs, hostclaim.BeginMove(id, addr, obs.Claim.Op.Exec, targetBox, to, now)); err != nil {
		if errors.Is(err, hostclaim.ErrConflict) || errors.Is(err, hostclaim.ErrWrongState) || errors.Is(err, hostclaim.ErrPendingChore) {
			jsonError(w, http.StatusConflict, "the host claim changed under this request. try again: "+err.Error())
			return
		}
		log.Printf("console: api instance move %s: claim CAS: %v", host, err)
		jsonError(w, http.StatusBadGateway, "could not write the host claim")
		return
	}
	s.moveTransition(w, r, acct, app, host, provision.MoveStartTransition(provision.MoveStart{ID: id, Incarnation: inc, From: rec.Region, To: to, Cut: cut, By: addr, Now: now}), http.StatusAccepted)
}

// moveSelection is the door's answer about the two regions of a move.
type moveSelection struct {
	Target  string // the one eligible box in `to`; "" when none
	Source  string // the one eligible box in `from`; "" when none (the door requires it to equal the claim's Op.Exec)
	Many    string // the region (to or from) with more than one eligible box; "" when neither
	FloorOK bool   // both regions have files; every file publishes moves_protocol >= ProtocolVersion and, when a floor is published, moves_floor_min_release == floor.MinRelease and prev_release "none" or at or above it
}

var errEdgesIncomplete = errors.New("console: the fleet's edges files could not all be read")

// selectMoveBoxes is the FIRST production caller of boxchoice.go's
// eligibleBoxes and chooseBox (main's tests exercise them; no door on
// main calls them yet, round-4 finding 1), so every input is composed
// here and none is borrowed from an integration that has not landed:
//
//   - the snapshot is s.liveEdges(ctx) (readLiveEdgesSnapshot, liveness
//     joined, regioncandidates.go:204): eligibleBoxes refuses a snapshot
//     whose complete() is false, and complete() wants BoxesComplete, which
//     only the live read computes; a plain readEdgesSnapshot would make
//     every box ineligible;
//   - verified is s.verifiedBoxes(ctx, snap, to, from): for every file of
//     the two regions, boxid.Load(ctx, s.cfg.Releases, f.BoxID) then
//     boxid.Verifier{Account: s.cfg.AWSAccount, Certs: s.boxCerts}.Verify
//     (verify.go:32; certs from boxid.EmbeddedCerts() once at server
//     start); a record that fails to load or verify leaves its box out of
//     the map, which eligibleBoxes reads as not eligible. s.cfg.AWSAccount
//     is new in this task: console.Config.AWSAccount, CARLOS_AWS_ACCOUNT in
//     cmd/console/main.go, the deployment's AWS account id (the Verifier's
//     trust anchor, boxid_test.go:62 shows the shape); unset means no box
//     verifies and the door answers "no box in <to> publishes an edges
//     file yet" (Plan 7's roll notes name the variable). If region HA's
//     plan 1a lands a field for the same value first, this task reuses
//     that name instead of adding a second;
//   - awsRegion per code is s.regionCands(snap)'s AWSRegion for that code
//     (the majority of the code's signed regions, regioncandidates.go:
//     178); a code with no candidate has no AWS region and no eligible box;
//   - homeName is s.cfg.HomeRegion and expectedFP is s.expectedSecretsFP(),
//     as regionCands passes them; lost is nil (Phase 1 consumes no loss
//     records: contract C6);
//   - running is nil, and chooseBox is UNCHANGED: its spread and
//     host-count preferences and its tie-break are never reached, because
//     a region with two eligible boxes is refused before chooseBox runs
//     (D15). Region HA owns the hash tie-break (L15, P5-D2); the one-box
//     refusal is what makes that safe here.
//
// Both regions are selected (round-5 finding 7): §7.1 requires the source
// to be the one eligible box of its region, and the door then requires
// the claim's Op.Exec to be that box.
//
// The floor (§11, K10, Task 13; round-5 finding 3): both regions must
// have at least one file; every file of either region must publish
// moves_protocol >= moves.ProtocolVersion (Task 1; absent reads as 0) and,
// when control/moves-protocol.json is published, moves_floor_min_release
// equal to its min_release (the box has armed its local floor files, so
// its units already select the recovery executable by the floor) and
// either prev_release "none" or prev_allowed_for equal to min_release
// (the box has judged its carlos.prev at or above the floor, Task 13). That is what makes the admission
// safe without any later asynchronous step on the boxes. An incomplete
// snapshot answers nothing: a box whose file could not be read may be
// below the floor or may be the second box of a region.
func (s *Server) selectMoveBoxes(ctx context.Context, to, from, app string) (moveSelection, error) {
	snap, err := s.liveEdges(ctx)
	if err != nil || !snap.complete() {
		return moveSelection{}, errEdgesIncomplete
	}
	floor, err := moves.ReadFloor(ctx, s.cfg.Releases)
	if err != nil {
		return moveSelection{}, err
	}
	aws := map[string]string{}
	for _, c := range s.regionCands(snap) {
		aws[c.Code] = c.AWSRegion
	}
	verified := s.verifiedBoxes(ctx, snap, to, from)
	fp := s.expectedSecretsFP()
	sel := moveSelection{FloorOK: true}
	seen := map[string]bool{}
	for _, f := range snap.Files {
		if f.Placement != to && f.Placement != from {
			continue
		}
		seen[f.Placement] = true
		if f.MovesProtocol < moves.ProtocolVersion {
			sel.FloorOK = false
		}
		if floor != nil {
			// The box's own verdict (Task 13: carlos.prev.allowed names the
			// floor .prev was judged at or above, by ReleaseAtOrAbove), or no
			// .prev at all. The console does not re-derive the comparison
			// from prev_release: the box's units select by that verdict.
			prevOK := f.PrevRelease == "none" || f.PrevAllowedFor == floor.MinRelease
			if f.MovesFloorMinRelease != floor.MinRelease || !prevOK {
				sel.FloorOK = false
			}
		}
	}
	if !seen[to] || !seen[from] {
		sel.FloorOK = false
	}
	for _, code := range []string{to, from} {
		cands := eligibleBoxes(snap, verified, code, aws[code], s.cfg.HomeRegion, fp, nil)
		if len(cands) > 1 {
			sel.Many = code
			return sel, nil
		}
		if c, ok := chooseBox(cands, nil, app); ok {
			if code == to {
				sel.Target = c.BoxID
			} else {
				sel.Source = c.BoxID
			}
		}
	}
	return sel, nil
}
```

`edgesFilePlacementView` (`instancesplacement.go:38`, what `readEdgesFiles` decodes) gains its three reader fields **in this task**, since `selectMoveBoxes` reads them (round-6 finding 1): `MovesProtocol int \`json:"moves_protocol"\``, `MovesFloorMinRelease string \`json:"moves_floor_min_release"\``, `PrevRelease string \`json:"prev_release"\`` and `PrevAllowedFor string \`json:"prev_allowed_for"\``; Task 13 adds the writer's side. Private storage is the instance's store binding (round-4 finding 13): `instanceStoreEnv(rec)` is `rec.Environment`, or `rec.Slug` when it has none, exactly the name the create door stamps (`apiinstances.go:1074-1079`), and `objstore.GetIn` (`objstore.go:236`) answers `nil` for no store; a read error is a 503, never a pass. The manifest's `PrivateStorage` policy is not consulted: it is mutable and create-time (`apiinstances.go:1960-1966`), so it says nothing about an existing instance. Task 14's round makes the same `GetIn` read before its first staging write and fails S1 with M-C17's sentence when a store has appeared since the request (`carlos store create --environment`). Tests: `TestMoveDoorRefusesABoundStoreNotAPolicy` (a record with a store under its slug and the policy off → M-C17 and no claim written; the policy on and no store → admitted; the store read failing → 503 and no claim written; the manifest read failing → 503). `TestSelectMoveBoxesComposesTheCreateDoorsInputs` (`boxselect_test.go`) builds a live fleet with `fleetFixture` (below) and checks: two verified boxes in `uk` → `Many == "uk"`; one verified box in `uk` and one unverifiable (its `boxid` record missing) → that one box is the target; no file in the source region → `Source == ""` and `FloorOK` false; a box whose file lacks `moves_protocol` → `FloorOK` false; a published floor and a box whose `prev_allowed_for` names an older floor or is absent, or whose `moves_floor_min_release` is absent → `FloorOK` false; `prev_release: "none"` → true; an incomplete snapshot → `errEdgesIncomplete`. The door test adds: a claim whose `Op.Exec` is not the source region's eligible box → 409 and no claim written (round-5 finding 7). The fixtures are `boxid.Publish`ed records signed by `boxidtest.NewSigner(t)`, so `Verifier.Verify` runs for real.

**The legacy door stays** (Task 0): today's bodies of `handleAPIInstanceMoveRequest`, `handleAPIInstanceMoveCut` and `handleAPIInstanceMoveAbort` are renamed `legacyHandleAPIInstanceMoveRequest` (and siblings) unchanged, and each new handler's first line is `if !s.cfg.MovesEnabled { s.legacyHandleAPIInstanceMove…(w, r); return }`; `handleAPIInstanceMoveResolve` answers 404 when the switch is off (the route did not exist before). The existing `TestAPIInstanceMoveVerbs` and `TestAPIInstanceMoveClassRails` run as they are with the switch off (no change in behaviour, which is the point); the new tests below set `fx.srv.cfg.MovesEnabled = true`.

**The target box** (spec rev 7.20 §7.1, D15): `selectMoveBoxes` above calls main's `eligibleBoxes(snap edgesSnapshot, verified map[string]boxid.Identity, placement, awsRegion, homeName, expectedFP string, lost map[string]bool) []boxCandidate` and `chooseBox(cands []boxCandidate, running map[string]boxLoad, app string) (boxCandidate, bool)` (`internal/console/boxchoice.go:28`, `:76`) with every input composed in this task (the doc comment names each source); **`chooseBox` is not changed**: Phase 1 refuses two candidates before it runs, so its tie-break is unreachable here and stays region HA's to redefine (L15). More than one candidate on either side → M-C21. The chosen box goes into `op.intent.target` (`BeginMove`'s `targetBox`), and T8 and T9 (Task 11) bind to it: the reporting box's own id must equal `op.intent.target`, not merely publish the placement. `handleAPIInstanceMoveCut` and `handleAPIInstanceMoveAbort` switch to `moveOperatorGate`. In `authcli.go`, the three mutation routes keep `svcrole.Allow(svcrole.Instance)` only so a service token meets the operator 404 rather than the role 403 leak; add `s.cliRoute("POST /api/cli/apps/{account}/{app}/instances/{host}/move/resolve", svcrole.Allow(svcrole.Instance), s.handleAPIInstanceMoveResolve)` with a handler that, for this plan, runs `moveOperatorGate` then answers 409 `"nothing to resolve yet"`; Plan 4 Task 10 and Plan 6 Task 2 give it its body. Imports: `crypto/rand`, `errors`, `os`, `slices`, `github.com/carlosframework/platform/internal/boxid`, `.../internal/hostclaim`, `.../internal/moves`, `.../internal/objstore`, `.../internal/release`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `nice -n 10 go test ./internal/console -count=1`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/console cmd/console internal/boxid
git commit -m "console: the move request door is operator-only and CASes the claim to moving (§7.1, §12, K2)

Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>"
```

---

### Task 5: Staging layout, `move.json`, and copy version ids

**Files:**
- Create: `internal/moves/staging.go`, `internal/moves/staging_test.go`
- Modify: `internal/lease/mirror.go` (`VersionedCopier`, `copyReceipt.DstVersionID`, `MirrorRound.Versions`, `MirrorPrefix`), `internal/lease/mirror_test.go`

**Interfaces:**
- Produces: `moves.StagingPrefix(host, opID) string` (`moves/<host>/<op>/`), `moves.ReplicaPrefix`, `moves.FilesPrefix`, `moves.TimersPrefix`, `moves.MoveJSONKey(host, opID)`, `moves.MoveJSON{MoveID, Incarnation, Host, From, To string}`, `moves.LaneKey(opID) = "moves/_lane/"+opID`, `moves.ReceiptsKey(host, opID) = "move-receipts/"+host+"/"+opID+".json"`, `moves.SnapshotsPrefix(host, opID) = "move-snapshots/"+host+"/"+opID+"/"`, `moves.ReportPrefix(acct, app, host, opID) = "moves/"+acct+"/"+app+"/"+host+"/"+opID+"/"` (deployment bucket), `moves.SourceReportKey/TargetReportKey/StoppedKey(prefix, role)/LogKey(prefix, seq, event)`.
- `lease.VersionedCopier interface{ CopyVersioned(ctx, srcBucket, srcKey, srcETag, dstBucket, dstKey string) (etag, versionID string, err error) }`; `lease.VersionedPutter interface{ PutVersioned(ctx, bucket, key string, body []byte) (versionID string, err error) }`; `MirrorRound.Versions map[string]string` (relative key → destination version id, for every current source key whose copy's version is known).

- [ ] **Step 1: Write the failing tests**

`internal/moves/staging_test.go`:

```go
package moves

import "testing"

func TestStagingKeysAreScopedPerOperation(t *testing.T) {
	host, op := "a.go.example.com", "mv_abcdefghijklmnopqrstuvwxyz"
	if StagingPrefix(host, op) != "moves/a.go.example.com/mv_abcdefghijklmnopqrstuvwxyz/" {
		t.Fatal(StagingPrefix(host, op))
	}
	if ReplicaPrefix(host, op) != StagingPrefix(host, op)+"replica/" || FilesPrefix(host, op) != StagingPrefix(host, op)+"files/" || TimersPrefix(host, op) != StagingPrefix(host, op)+"timers/" {
		t.Fatal("subprefixes")
	}
	if MoveJSONKey(host, op) != StagingPrefix(host, op)+"move.json" {
		t.Fatal(MoveJSONKey(host, op))
	}
	if LaneKey(op) != "moves/_lane/mv_abcdefghijklmnopqrstuvwxyz" || ReceiptsKey(host, op) != "move-receipts/a.go.example.com/mv_abcdefghijklmnopqrstuvwxyz.json" || SnapshotsPrefix(host, op) != "move-snapshots/a.go.example.com/mv_abcdefghijklmnopqrstuvwxyz/" {
		t.Fatal("source-bucket keys")
	}
	p := ReportPrefix("bab", "app", host, op)
	if p != "moves/bab/app/a.go.example.com/mv_abcdefghijklmnopqrstuvwxyz/" || StoppedKey(p, "source") != p+"stopped-source.json" || TargetReportKey(p) != p+"target.json" || SourceReportKey(p) != p+"source.json" || LogKey(p, 7, "flipped") != p+"log/0000007-flipped.json" {
		t.Fatal("deployment-bucket keys")
	}
	// The park scope grammar has no trailing slash (claim rev 6.23 §2).
	if ScopeLocation(host, op) != "moves/a.go.example.com/mv_abcdefghijklmnopqrstuvwxyz" {
		t.Fatal(ScopeLocation(host, op))
	}
}
```

`internal/lease/mirror_test.go` (beside the existing fake mirror in that file):

```go
// fakeVersionedMirror is fakeMirror plus version ids on copies and puts,
// the S3 behaviour MirrorPrefix records for the seal (moves spec §7.3).
type fakeVersionedMirror struct {
	*fakeMirror
	n int
}

func (f *fakeVersionedMirror) CopyVersioned(ctx context.Context, sb, sk, se, db, dk string) (string, string, error) {
	etag, err := f.fakeMirror.Copy(ctx, sb, sk, se, db, dk)
	if err != nil {
		return "", "", err
	}
	f.n++
	return etag, fmt.Sprintf("v%d", f.n), nil
}

func (f *fakeVersionedMirror) PutVersioned(ctx context.Context, b, k string, body []byte) (string, error) {
	if err := f.fakeMirror.Put(ctx, b, k, body); err != nil {
		return "", err
	}
	f.n++
	return fmt.Sprintf("v%d", f.n), nil
}

func TestMirrorPrefixRecordsDestinationVersions(t *testing.T) {
	f := &fakeVersionedMirror{fakeMirror: newFakeMirror()}
	f.put("src", "instances/h/0000/a.ltx", "e1")
	f.put("src", "instances/h/0009/s.ltx", "e2")
	rc := Receipts{Bucket: "src", Key: "move-receipts/h/mv.json"}
	r1, err := MirrorPrefix(context.Background(), f, "src", "instances/h/", "dst", "moves/h/mv/replica/", rc)
	if err != nil {
		t.Fatal(err)
	}
	if r1.Versions["0000/a.ltx"] == "" || r1.Versions["0009/s.ltx"] == "" {
		t.Fatalf("versions after round 1: %v", r1.Versions)
	}
	// Round 2 copies nothing; the versions come from the receipts.
	r2, err := MirrorPrefix(context.Background(), f, "src", "instances/h/", "dst", "moves/h/mv/replica/", rc)
	if err != nil {
		t.Fatal(err)
	}
	if r2.BytesCopied != 0 || r2.Versions["0000/a.ltx"] != r1.Versions["0000/a.ltx"] || len(r2.Versions) != 2 {
		t.Fatalf("round 2: %+v", r2)
	}
	// A crash between the copy and the receipt write: the next round sees
	// the destination's ETag equal to the source's but no receipt (or a
	// receipt for an older version of the key). It recopies rather than
	// sealing a version it cannot vouch for.
	f.putSized("src", "instances/h/0000/a.ltx", "e1-new", 64)
	f.n++ // a copy whose receipt was never persisted
	f.store("dst", "moves/h/mv/replica/0000/a.ltx", fakeObject{MirrorObject{ETag: "e1-new", Size: 64}, "e1-new"})
	r4, err := MirrorPrefix(context.Background(), f, "src", "instances/h/", "dst", "moves/h/mv/replica/", rc)
	if err != nil || r4.Versions["0000/a.ltx"] == r1.Versions["0000/a.ltx"] || r4.Changed == 0 || r4.BytesCopied != 64 {
		t.Fatalf("stale receipt sealed: %+v %v", r4, err)
	}
	// The plain store's second identical round copies nothing (the
	// existing TestMirrorPrefix contract, kept): see the next block.
	// A plain MirrorStore records no versions and keeps today's rule: an
	// equal ETag skips the copy with no receipt needed.
	g := newFakeMirror()
	g.putSized("src", "instances/h/0000/a.ltx", "e1", 64)
	r3, err := MirrorPrefix(context.Background(), g, "src", "instances/h/", "dst", "moves/h/mv/replica/", rc)
	if err != nil || r3.Versions != nil || r3.BytesCopied != 64 {
		t.Fatalf("plain store round 1: %+v %v", r3, err)
	}
	r3b, err := MirrorPrefix(context.Background(), g, "src", "instances/h/", "dst", "moves/h/mv/replica/", rc)
	if err != nil || r3b.Changed != 0 || r3b.BytesCopied != 0 {
		t.Fatalf("plain store recopied an unchanged object: %+v %v", r3b, err)
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `nice -n 10 go test ./internal/moves ./internal/lease -run 'TestStagingKeys|TestMirrorPrefixRecordsDestinationVersions' -count=1`
Expected: FAIL, undefined symbols.

- [ ] **Step 3: Write minimal implementation**

`internal/moves/staging.go`:

```go
package moves

import "fmt"

// The staging layout (§7.3): one prefix per operation in the target
// bucket, one subprefix per artifact class, so MirrorPrefix on replica/
// can never delete an archive, a snapshot or move.json.
func StagingPrefix(host, opID string) string { return "moves/" + host + "/" + opID + "/" }
func ReplicaPrefix(host, opID string) string { return StagingPrefix(host, opID) + "replica/" }
func FilesPrefix(host, opID string) string   { return StagingPrefix(host, opID) + "files/" }
func TimersPrefix(host, opID string) string  { return StagingPrefix(host, opID) + "timers/" }
func MoveJSONKey(host, opID string) string   { return StagingPrefix(host, opID) + "move.json" }

// ScopeLocation is the lane as a park scope location: no trailing slash
// (claim rev 6.23 §2 grammar, INV-23).
func ScopeLocation(host, opID string) string { return "moves/" + host + "/" + opID }

// MoveJSON is written create-only before the first round (§7.3). The
// landing requires its incarnation.
type MoveJSON struct {
	MoveID      string `json:"move_id"`
	Incarnation string `json:"incarnation"`
	Host        string `json:"host"`
	From        string `json:"from"`
	To          string `json:"to"`
}

// LaneKey is T10's probe object in the source bucket (§7.3).
func LaneKey(opID string) string { return "moves/_lane/" + opID }

// Source-bucket keys: receipts and sealed snapshots, per operation (§6.3).
func ReceiptsKey(host, opID string) string     { return "move-receipts/" + host + "/" + opID + ".json" }
func SnapshotsPrefix(host, opID string) string { return "move-snapshots/" + host + "/" + opID + "/" }

// Deployment-bucket keys (§5.3, §7.3, §13): reports, evidence and the log.
func ReportPrefix(acct, app, host, opID string) string {
	return "moves/" + acct + "/" + app + "/" + host + "/" + opID + "/"
}
func SourceReportKey(prefix string) string      { return prefix + "source.json" }
func TargetReportKey(prefix string) string      { return prefix + "target.json" }
func StoppedKey(prefix, role string) string     { return prefix + "stopped-" + role + ".json" }
func LogKey(prefix string, seq int, event string) string {
	return fmt.Sprintf("%slog/%07d-%s.json", prefix, seq, event)
}
```

`internal/lease/mirror.go`: add after `MirrorStore`:

```go
// VersionedCopier is the optional half of MirrorStore a versioned bucket
// supports: the copy's response carries the destination's version id,
// which a move's seal records (moves spec §7.3, "seal by version"). The
// source never lists the target's staging, so the response is the only
// place the id can come from. Only the staging mirror (Task 6,
// lease.NewStagingMirror, through Task 14's guardedMirror) implements it;
// the ordinary s3Mirror and every plain MirrorStore record no versions and
// MirrorRound.Versions stays empty, so production mirroring (NewS3Mirror,
// the legacy worker) is unchanged (round-4 finding 7).
type VersionedCopier interface {
	CopyVersioned(ctx context.Context, srcBucket, srcKey, srcETag, dstBucket, dstKey string) (etag, versionID string, err error)
}

// VersionedPutter is the same for Put: the archive, the timers snapshot
// and move.json are sealed by the version their PUT returned.
type VersionedPutter interface {
	PutVersioned(ctx context.Context, bucket, key string, body []byte) (versionID string, err error)
}
```

`MirrorRound` gains `Versions map[string]string` (doc: relative key → destination version id for every current source key with a known copy). `copyReceipt` gains `DstVersionID string \`json:"dst_version_id,omitempty"\``. In `MirrorPrefix`: `versioned := m.(VersionedCopier)` decides the mode once; `round.Versions` is non-nil only when `versioned`. **The plain `MirrorStore` path is unchanged** (round-3 finding 4: `TestMirrorPrefix` requires a second identical round to copy nothing, and the legacy worker depends on it): the `staged && d.ETag == s.ETag` early-continue and the receipt-match branch keep their exact behaviour. **Only when `versioned`** does a receipt have to vouch for the version: in the equal-ETag branch, read the receipt; if `rcpt.SrcETag == s.ETag && rcpt.SrcSize == s.Size && rcpt.DstETag == d.ETag && d.Size == s.Size && rcpt.DstVersionID != ""`, record `round.Versions[r] = rcpt.DstVersionID` and continue; otherwise fall through to the copy (a copy whose receipt was lost, or a receipt from an earlier version of the key, is recopied, which yields a fresh version id; the stale version stays unreferenced). The **receipt-match branch** (`mirror.go:190-203`: `staged` with differing ETags, the multipart-source case, where the destination's ETag never equals the source's) gets the same rule (round-5 finding 8): when `versioned`, the match additionally requires `rcpt.DstVersionID != ""`, which is recorded in `round.Versions[r]`; a matching receipt without a version (written by the plain path, or before this task) falls through to the copy. `TestVersionedMirrorRecordsMultipartVersions`: a fake whose `CopyVersioned` answers a destination ETag different from the source's (as a multipart copy does) and a version id; round one copies and records every version; round two copies nothing and `Versions` still names every key; a receipt hand-written without `dst_version_id` is recopied exactly once and then carries one. Replace the copy call with:

```go
		var etag, ver string
		var err error
		if vc, ok := m.(VersionedCopier); ok {
			etag, ver, err = vc.CopyVersioned(ctx, srcBucket, sk, s.ETag, dstBucket, dk)
		} else {
			etag, err = m.Copy(ctx, srcBucket, sk, s.ETag, dstBucket, dk)
		}
```

and after a successful copy always write a receipt when `ver != ""` or the ETag differs: `book.set(ctx, r, copyReceipt{SrcETag: s.ETag, SrcSize: s.Size, DstETag: etagOrSrc, DstVersionID: ver})` where `etagOrSrc` is `etag` when non-empty else `s.ETag`; record `round.Versions[r] = ver` when `ver != ""`. **`s3Mirror` does not implement either interface** (round-4 finding 7): `NewS3Mirror`'s production path, the legacy worker's, would otherwise enter the receipt-required mode with the switch off, and an unversioned destination can never supply a version receipt, so every unchanged object would be recopied every round. Version collection is opt-in: the only producer is Task 6's `*lease.StagingMirror`, reached only through Task 14's `guardedMirror` under the switch. `TestPlainS3MirrorRecordsNoVersions` asserts `_, ok := interface{}(&s3Mirror{}).(VersionedCopier); !ok` and the same for `VersionedPutter`, so a later change cannot flip the production mode by accident.

- [ ] **Step 4: Run tests to verify they pass**

Run: `nice -n 10 go test ./internal/moves ./internal/lease -count=1`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/moves/staging.go internal/moves/staging_test.go internal/lease/mirror.go internal/lease/mirror_test.go
git commit -m "moves: per-operation staging keys; lease: copies record their destination version ids (§7.3)

Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>"
```

---

### Task 6: The staging-work lease and the `SafeUntil` guard

**Files:**
- Create: `internal/moves/lease.go`, `internal/moves/lease_test.go`, `internal/lease/staging.go`, `internal/lease/staging_test.go`
- Modify: `internal/lease/lease.go` (`AcquireTTL`, `RenewMargin` exported), `internal/lease/leasetest/bucket.go` and `s3server.go` (a plain `PUT` stores a new version beside the create-only `PUT`, as S3 with versioning on does; `putLocked`), `internal/lease/leasetest/s3server_test.go` (`TestS3ServerPlainPutCreatesAVersion`; the create-only path keeps its existing test)

**Interfaces:**
- Consumes: `lease.acquireTTL(ctx, bucket, prefix, region, ttl)` (`lease.go:129`, exported in this task as `lease.AcquireTTL`), `(*lease.Held).SafeUntil() (time.Time, error)`, `Release`; the SDK's SigV4 signer, `github.com/aws/aws-sdk-go-v2/aws/signer/v4` (in the pinned `aws-sdk-go-v2 v1.44.0`): `v4.NewSigner()` and `(Signer).SignHTTP(ctx, credentials aws.Credentials, r *http.Request, payloadHash, service, region string, signingTime time.Time, ...) error`; `aws.Config.Credentials.Retrieve(ctx)` for the credentials the mirror's clients already load. **There is no copy presigner in S3 v1.105.0** (round-3 finding 3), so the staging mirror signs by hand: `lease.NewStagingMirror(ctx, srcRegion, dstRegion string) (*StagingMirror, error)` is a `MirrorStore` plus `VersionedCopier`/`VersionedPutter` whose every mutation builds the plain S3 REST request itself, signs it with `SignHTTP` at **the timestamp `Guarded.Before` captured for its check** (`signAt`, a parameter of every mutation; the mirror reads no clock of its own for signing, round-4 finding 3), and sends it once with `http.Client{Timeout: 120 * time.Second}` and no retry:
  - `CopyVersionedAt(ctx, signAt time.Time, srcBucket, srcKey, srcETag, dstBucket, dstKey)`: `PUT https://<dstBucket>.s3.<dstRegion>.amazonaws.com/<dstKey>` with headers `x-amz-copy-source: /<srcBucket>/<url-escaped srcKey>`, `x-amz-copy-source-if-match: "<srcETag>"` when `srcETag != ""`, payload hash `UNSIGNED-PAYLOAD`; a 200 whose body is `<CopyObjectResult><ETag>…</ETag>…` gives the ETag (unquoted), and the `x-amz-version-id` response header the version id; a 412 `PreconditionFailed` (the error XML's `<Code>`) is `ErrCopySourceChanged`; any other non-2xx is an error naming the code; a 200 with an `<Error>` body (S3's late-failure form for copies) is an error too.
  - `PutVersionedAt(ctx, signAt, bucket, key, body)`: `PUT` with the body's SHA-256 as the payload hash (`x-amz-content-sha256`) and `Content-Type: application/json`; `x-amz-version-id` is the version id. `PutIfAbsentVersionedAt(ctx, signAt, bucket, key, body)` adds `If-None-Match: *` and maps 412 to `lease.ErrExists` (the guarded create-only put `move.json` needs, Task 14).
  - `DeleteAt(ctx, signAt, bucket, key)`: `DELETE`, 204.
  - `*StagingMirror` deliberately satisfies **none** of `VersionedCopier`, `VersionedPutter` or `MirrorStore`'s mutations: every signed mutation needs a `signAt`, and only `Guarded.Before` hands one out, so no code path can sign outside the check. Task 14's `guardedMirror` is the adapter that implements those interfaces by calling `Before` and the `At` methods.
  - `List` and `Get` delegate to the ordinary `s3Mirror` (reads are not mutations; the guard is about writes landing after the lease).
  - No clock on the struct: the signing time is the guard's. `Credentials aws.CredentialsProvider` from the dst client's config; `Endpoint` override for tests (`NewStagingMirrorAt(t, url, bucketRegion)`).
  A caller that wants a retry calls again, through a fresh `Guarded.Before`, which captures a new timestamp. This is §7.3's "the signature is computed at that check, with the check's time as its `X-Amz-Date`, and never recomputed" made literal: the check's timestamp IS the signing time, so a pause of any length between the check and the signing (a VM freeze included) yields a signature dated at the check, which S3 refuses once that date is 15 minutes old, exactly the life the guard required of the lease. The residual gap is the one the spec names (§7.3, model 14): between the signing and the socket write, covered by the skew allowance and the bounded request timeout.
- Produces: `moves.StagingLeaseTTL = 45 * time.Minute` (D3: the ordinary 15-minute `LeaseTTL` cannot leave the signature's life in front of `SafeUntil`); `moves.StagingLeasePrefix(targetRegion, host string) = "control/staging-leases/"+targetRegion+"/"+host`; `moves.SafeUntilGuard interface{ SafeUntil() (time.Time, error) }`; `moves.Guarded{Lease SafeUntilGuard; Now func() time.Time; Skew time.Duration}` with `(g Guarded) Before(fn func(signAt time.Time) error) error`: `lease.Held.SafeUntil` already subtracts the renewal margin; the §7.3 rule subtracts the signature's whole life, so `Before` reads `now := g.Now()` once, refuses with `moves.ErrLeaseUnsafe` when `now.Add(SignatureLife + Skew).After(safe)` (`SignatureLife = 15 * time.Minute`, `Skew` default 1 min) and otherwise calls `fn(now)` at once in the same goroutine, handing it the very timestamp it checked. The lane's retry loop (Task 14) calls `Before` again for each retry; nothing retries inside `fn`.

- [ ] **Step 1: Write the failing test**

```go
package moves

import (
	"errors"
	"testing"
	"time"
)

type fixedLease struct{ until time.Time }

func (f fixedLease) SafeUntil() (time.Time, error) { return f.until, nil }

// §7.3 "sign only before SafeUntil, and sign at the check": the guard
// leaves room for the signature's whole valid life and the clock skew.
func TestGuardedRefusesWithinTheSignatureLife(t *testing.T) {
	t0 := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	g := Guarded{Lease: fixedLease{t0.Add(30 * time.Minute)}, Now: func() time.Time { return t0 }, Skew: time.Minute}
	ran := 0
	var got time.Time
	if err := g.Before(func(at time.Time) error { ran++; got = at; return nil }); err != nil || ran != 1 || !got.Equal(t0) {
		t.Fatalf("29 minutes of room: err %v ran %d signAt %v", err, ran, got)
	}
	g.Now = func() time.Time { return t0.Add(14*time.Minute + 1*time.Second) }
	if err := g.Before(func(time.Time) error { ran++; return nil }); !errors.Is(err, ErrLeaseUnsafe) || ran != 1 {
		t.Fatalf("inside the 15 min + skew window: err %v ran %d", err, ran)
	}
	if StagingLeasePrefix("uk", "a.go.example.com") != "control/staging-leases/uk/a.go.example.com" {
		t.Fatal(StagingLeasePrefix("uk", "a.go.example.com"))
	}
	// The real settings: a fresh staging lease (45 min TTL) is usable for
	// its first 29 minutes minus the renewal margin; the ordinary 15 min
	// lease would never pass the guard, which is why StagingLeaseTTL exists.
	if StagingLeaseTTL <= SignatureLife+DefaultSkew+15*time.Minute {
		t.Fatalf("StagingLeaseTTL %v leaves no room for the signature life", StagingLeaseTTL)
	}
}

// The real lease settings, by arithmetic: lease.Held's SafeUntil is
// Until minus the renewal margin, so a fresh lease's SafeUntil is at most
// TTL ahead. A fresh StagingLeaseTTL lease passes the guard; a fresh
// lease.LeaseTTL lease never can, which is why StagingLeaseTTL exists.
// lease.AcquireTTL itself is covered where lease's own Acquire tests are
// (lease_test.go, S3-gated): this package adds no second S3 fixture.
func TestGuardAgainstRealLeaseSettings(t *testing.T) {
	t0 := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	fresh := func(ttl time.Duration) SafeUntilGuard {
		return fixedLease{t0.Add(ttl - lease.RenewMargin)} // what Held.SafeUntil answers right after Acquire; RenewMargin exported in this task
	}
	if err := (Guarded{Lease: fresh(StagingLeaseTTL), Now: func() time.Time { return t0 }}).Before(func(time.Time) error { return nil }); err != nil {
		t.Fatalf("a fresh staging lease is refused: %v", err)
	}
	if err := (Guarded{Lease: fresh(lease.LeaseTTL), Now: func() time.Time { return t0 }}).Before(func(time.Time) error { return nil }); !errors.Is(err, ErrLeaseUnsafe) {
		t.Fatalf("a fresh 15 minute lease passed the guard: %v", err)
	}
}

// The staging mirror signs at the check and never again: a request
// carries the X-Amz-Date of the timestamp Guarded.Before captured, and a
// second attempt is a second Before. The fixture is a recording handler
// (the test asserts the signed header, not AWS's acceptance of it) in
// front of internal/lease/leasetest's local S3 (NewVersionedBucket with
// the bucket added, NewS3Server), which this task extends to store a plain
// PUT as a new version beside its create-only PUT (round-4 finding 9: on
// main a plain PUT answers 501; S3 with versioning on stores a version).
func TestStagingMirrorSignsAtTheCheck(t *testing.T) {
	bucket := leasetest.NewVersionedBucket()
	bucket.AddBucket("data-uk")
	handler, _ := leasetest.NewS3Server(bucket, "data-uk")
	var dates []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dates = append(dates, r.Header.Get("X-Amz-Date"))
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	m := lease.NewStagingMirrorAt(t, srv.URL, "eu-west-2") // the test constructor beside NewStagingMirror: static test credentials, the endpoint override, path-style addressing
	t0 := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	now := t0
	g := Guarded{Lease: fixedLease{t0.Add(30 * time.Minute)}, Now: func() time.Time { return now }}
	// First write: checked and signed at t0.
	if err := g.Before(func(at time.Time) error {
		_, err := m.PutVersionedAt(context.Background(), at, "data-uk", "moves/h/mv/timers/t.json", []byte("{}"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Second write: the check happens at t0+3m; then the goroutine pauses
	// past every bound before the request is signed and sent. The
	// signature must carry the CHECK's time, so no pause can mint a fresh
	// signature after the lease is gone (round-4 finding 3).
	now = t0.Add(3 * time.Minute)
	if err := g.Before(func(at time.Time) error {
		now = t0.Add(40 * time.Minute) // the pause: the wall clock is past the lease
		_, err := m.PutVersionedAt(context.Background(), at, "data-uk", "moves/h/mv/timers/t.json", []byte("{}"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(dates) != 2 || dates[0] != "20261006T090000Z" || dates[1] != "20261006T090300Z" {
		t.Fatalf("X-Amz-Date per request must be the check's time: %v", dates)
	}
	// The lease is now unsafe: a third Before refuses and sends nothing.
	if err := g.Before(func(time.Time) error { t.Fatal("signed after the bound"); return nil }); !errors.Is(err, ErrLeaseUnsafe) || len(dates) != 2 {
		t.Fatalf("after the bound: %v, %d requests", err, len(dates))
	}
	// create-only through the same signed path
	now = t0.Add(4 * time.Minute)
	put := func() error {
		return g.Before(func(at time.Time) error {
			_, err := m.PutIfAbsentVersionedAt(context.Background(), at, "data-uk", "moves/h/mv/move.json", []byte("{}"))
			return err
		})
	}
	if err := put(); err != nil {
		t.Fatal(err)
	}
	if err := put(); !errors.Is(err, lease.ErrExists) {
		t.Fatalf("second create-only put: %v", err)
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `nice -n 10 go test ./internal/moves -run TestGuardedRefusesWithinTheSignatureLife -count=1`
Expected: FAIL, `undefined: Guarded`.

- [ ] **Step 3: Write minimal implementation**

```go
package moves

import (
	"errors"
	"fmt"
	"time"
)

// SignatureLife is how long S3 accepts a SigV4 signature (15 minutes,
// verified §15 step 8). A staging writer may sign only while its lease is
// safe for that whole life plus the clock skew (§7.3, model 14, 18).
const SignatureLife = 15 * time.Minute

// StagingLeaseTTL is the staging-work lease's term (D3). The ordinary
// lease.LeaseTTL is 15 minutes, which can never leave SignatureLife plus
// the skew in front of SafeUntil; 45 minutes gives every renewal cycle
// room, and the renewer keeps the bound ahead while the lane works.
const StagingLeaseTTL = 45 * time.Minute

// DefaultSkew is the clock-skew allowance the guard subtracts.
const DefaultSkew = time.Minute

var ErrLeaseUnsafe = errors.New("moves: staging lease too close to its end to sign another request")

// StagingLeasePrefix is the claim's shared staging-work lease (claim C3,
// §7.3 D3): in the deployment bucket, keyed by target region and host, so
// a source that cannot read the target's lock.json still excludes other
// writers of the same lane.
func StagingLeasePrefix(targetRegion, host string) string {
	return "control/staging-leases/" + targetRegion + "/" + host
}

// SafeUntilGuard is the one method of *lease.Held the guard reads.
type SafeUntilGuard interface{ SafeUntil() (time.Time, error) }

// Guarded wraps every staging request: the check runs immediately before
// fn signs, and fn signs AT THE CHECK'S TIMESTAMP, which Before hands it.
// A request that cannot complete within the signature's life before the
// lease ends is dropped; a request signed at the check and sent after any
// pause carries a date S3 stops accepting exactly when the guard's bound
// said it must. fn must issue exactly one request through a client that
// signs once, at signAt, and never retries (lease.NewStagingMirror's At
// methods); a caller that wants a retry calls Before again.
type Guarded struct {
	Lease SafeUntilGuard
	Now   func() time.Time
	Skew  time.Duration
}

func (g Guarded) Before(fn func(signAt time.Time) error) error {
	safe, err := g.Lease.SafeUntil()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrLeaseUnsafe, err)
	}
	skew := g.Skew
	if skew == 0 {
		skew = DefaultSkew
	}
	now := g.Now()
	if now.Add(SignatureLife + skew).After(safe) {
		return ErrLeaseUnsafe
	}
	return fn(now)
}
```

- [ ] **Step 4: Run test to verify it passes**

Run: `nice -n 10 go test ./internal/moves -count=1`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/moves/lease.go internal/moves/lease_test.go internal/lease
git commit -m "moves: the staging-work lease (45 min TTL) and the SafeUntil guard; lease: AcquireTTL and the single-signature staging mirror (§7.3)

Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>"
```

---

### Task 7: The files archive

**Files:**
- Create: `internal/moves/archive/archive.go`, `internal/moves/archive/seal.go`, `internal/moves/archive/archive_test.go`
- Modify: `go.mod`, `go.sum` (add `github.com/klauspost/compress`)

**Interfaces:**
- Consumes: `appconfig.Seal(pub *ecdh.PublicKey, b appconfig.Binding, plaintext []byte) (string, error)`, `appconfig.Open(priv, b, envelope) ([]byte, error)`, `appconfig.Binding{Account, App}`.
- Produces: `archive.Cap = 256 << 20`; `archive.Entry{Path string; Size int64; SHA256 string}`; `archive.Manifest{V int; Op, Incarnation string; Plain, Sealed string; Bytes int64; Entries []Entry; SealedKey string; Chunk int}`; `archive.Build(filesDir, envPath string, w io.Writer) (plain string, entries []Entry, bytes int64, err error)` (tar sorted, owners and times zeroed, modes kept, regular files and directories only, `.files-gen` excluded, `<host>.env` as entry `env`; `ErrSpecialFile` names the path; `ErrOverCap`); `archive.PlainDigest(filesDir, envPath string) (string, int64, int, error)` (the same walk without compression, for `stopped`, §8.3); `archive.Seal(plain io.Reader, pub *ecdh.PublicKey, b appconfig.Binding, w io.Writer) (sealedKey string, sealedSHA string, err error)` (fresh 256-bit key, AES-256-GCM over 1 MiB chunks, nonce = chunk index, last chunk flagged); `archive.Open(sealed io.Reader, sealedKey string, priv *ecdh.PrivateKey, b appconfig.Binding, w io.Writer) error`; `archive.Extract(r io.Reader, filesDir, envPath string) error` (refuses `..`, absolute paths and anything but regular files and directories).

- [ ] **Step 1: Write the failing tests**

```go
package archive

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
)

func filesFixture(t *testing.T) (dir, env string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "h")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("alpha"), 0o644)
	os.WriteFile(filepath.Join(dir, "sub", "b.bin"), []byte{1, 2, 3}, 0o600)
	os.WriteFile(filepath.Join(dir, ".files-gen"), []byte(`{"op":"x"}`), 0o644)
	// A legal application file named env, and a directory named env with
	// a file in it: both must survive beside the <host>.env overlay.
	os.WriteFile(filepath.Join(dir, "env"), []byte("app-env"), 0o644)
	os.MkdirAll(filepath.Join(dir, "sub", "env"), 0o755)
	os.WriteFile(filepath.Join(dir, "sub", "env", "x"), []byte("x"), 0o644)
	env = filepath.Join(t.TempDir(), "h.env")
	os.WriteFile(env, []byte("CARLOS_ADMIN_TOKEN=t\n"), 0o600)
	return dir, env
}

// §8.1: equal content gives equal plaintext; the marker is excluded.
func TestBuildIsDeterministicAndExcludesTheMarker(t *testing.T) {
	dir, env := filesFixture(t)
	var b1, b2 bytes.Buffer
	p1, entries, n, err := Build(dir, env, &b1)
	if err != nil {
		t.Fatal(err)
	}
	os.Chtimes(filepath.Join(dir, "a.txt"), time.Unix(1, 0), time.Unix(1, 0))
	p2, _, _, err := Build(dir, env, &b2)
	if err != nil || p1 != p2 || !bytes.Equal(b1.Bytes(), b2.Bytes()) {
		t.Fatalf("not deterministic: %q %q %v", p1, p2, err)
	}
	paths := map[string]bool{}
	for _, e := range entries {
		paths[e.Path] = true
	}
	if paths["files/.files-gen"] || !paths["files/a.txt"] || !paths["files/sub/b.bin"] || !paths["env"] || !paths["files/env"] || !paths["files/sub/env/x"] || n != 5+3+7+1+len("CARLOS_ADMIN_TOKEN=t\n") {
		t.Fatalf("entries %v bytes %d", entries, n)
	}
	// An application file and directory named "env" are legal and carried
	// under files/, never confused with the overlay (round-tripped in
	// TestSealOpenExtractRoundTrip through the extra fixture entries).
	plain, bytesN, count, err := PlainDigest(dir, env)
	if err != nil || plain != p1 || bytesN != n || count != len(entries) {
		t.Fatalf("PlainDigest %q %d %d %v, want %q %d %d", plain, bytesN, count, err, p1, n, len(entries))
	}
}

// Review Focus 3: a symlink refuses with its path.
func TestArchiveRefusesSpecialFiles(t *testing.T) {
	dir, env := filesFixture(t)
	os.Symlink("a.txt", filepath.Join(dir, "link"))
	_, _, _, err := Build(dir, env, &bytes.Buffer{})
	if !errors.Is(err, ErrSpecialFile) || !strings.Contains(err.Error(), "link") {
		t.Fatalf("symlink: %v", err)
	}
}

// A crafted archive naming one destination twice (two "env" entries, or
// "files/a" and "files/./a") is refused before any byte is written.
func TestExtractRefusesDuplicateDestinations(t *testing.T) {
	var buf bytes.Buffer
	zw, _ := zstd.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, name := range []string{"env", "env"} {
		tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Size: 1, Mode: 0o600})
		tw.Write([]byte("x"))
	}
	tw.Close()
	zw.Close()
	out := t.TempDir()
	if err := Extract(bytes.NewReader(buf.Bytes()), out, filepath.Join(out, "h.env")); !errors.Is(err, ErrBadPath) {
		t.Fatalf("duplicate env: %v", err)
	}
}

func TestArchiveCapIsEnforcedWhileStreaming(t *testing.T) {
	dir, env := filesFixture(t)
	f, _ := os.Create(filepath.Join(dir, "big"))
	f.Truncate(Cap + 1)
	f.Close()
	if _, _, _, err := Build(dir, env, &bytes.Buffer{}); !errors.Is(err, ErrOverCap) {
		t.Fatalf("over cap: %v", err)
	}
}

func TestSealOpenExtractRoundTrip(t *testing.T) {
	dir, env := filesFixture(t)
	var tarz bytes.Buffer
	plain, _, _, err := Build(dir, env, &tarz)
	if err != nil {
		t.Fatal(err)
	}
	privB64, pubB64, _ := appconfig.GenerateKey()
	priv, _ := appconfig.ParsePrivateKey(privB64, "test")
	pub, _ := appconfig.ParsePublicKey(pubB64, "test")
	b := appconfig.Binding{Account: "bab", App: "app"}
	var sealed bytes.Buffer
	key, sealedSHA, err := Seal(bytes.NewReader(tarz.Bytes()), pub, b, &sealed)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(sealed.Bytes())
	if sealedSHA != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Fatal("sealed digest")
	}
	var opened bytes.Buffer
	if err := Open(bytes.NewReader(sealed.Bytes()), key, priv, b, &opened); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(opened.Bytes(), tarz.Bytes()) {
		t.Fatal("open != build")
	}
	// A flipped byte fails: GCM, not a checksum.
	bad := append([]byte{}, sealed.Bytes()...)
	bad[len(bad)/2] ^= 1
	if err := Open(bytes.NewReader(bad), key, priv, b, &bytes.Buffer{}); err == nil {
		t.Fatal("tampered archive opened")
	}
	// Another binding cannot open the data key.
	if err := Open(bytes.NewReader(sealed.Bytes()), key, priv, appconfig.Binding{Account: "bab", App: "other"}, &bytes.Buffer{}); err == nil {
		t.Fatal("wrong binding opened")
	}
	out := filepath.Join(t.TempDir(), "out")
	outEnv := filepath.Join(t.TempDir(), "out.env")
	if err := Extract(bytes.NewReader(opened.Bytes()), out, outEnv); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(out, "sub", "b.bin"))
	envGot, _ := os.ReadFile(outEnv)
	appEnv, _ := os.ReadFile(filepath.Join(out, "env"))
	nested, _ := os.ReadFile(filepath.Join(out, "sub", "env", "x"))
	if string(got) != "\x01\x02\x03" || string(envGot) != "CARLOS_ADMIN_TOKEN=t\n" || string(appEnv) != "app-env" || string(nested) != "x" {
		t.Fatal("extract content")
	}
	p2, _, _, _ := PlainDigest(out, outEnv)
	if p2 != plain {
		t.Fatal("extracted tree has another plain digest")
	}
	// Encryption is randomized (§8.2).
	var sealed2 bytes.Buffer
	Seal(bytes.NewReader(tarz.Bytes()), pub, b, &sealed2)
	if bytes.Equal(sealed.Bytes(), sealed2.Bytes()) {
		t.Fatal("deterministic sealing")
	}
}
```

(`strings` and `time` imports as needed.)

- [ ] **Step 2: Run tests to verify they fail**

Run: `nice -n 10 go test ./internal/moves/archive -count=1`
Expected: FAIL (package does not exist).

- [ ] **Step 3: Write minimal implementation**

`go get github.com/klauspost/compress@latest` (then `go mod tidy`). `archive.go`:

```go
// Package archive is the files archive of the move-any-app design §8: a
// deterministic tar of the files directory and <host>.env, zstd, then
// sealed under the deployment's config keypair.
package archive

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// Cap is the archive's plaintext cap (M5), enforced while streaming.
const Cap int64 = 256 << 20

// MarkerName is the protocol marker inside the files directory, never
// archived or digested (§5.1, §6.1 F5).
const MarkerName = ".files-gen"

// EnvEntry is <host>.env's path inside the archive; FilesPrefix is the
// files directory's namespace. The two never overlap.
const (
	EnvEntry    = "env"
	FilesPrefix = "files/"
)

var (
	ErrSpecialFile = errors.New("archive: only regular files and directories move")
	ErrOverCap     = errors.New("archive: the files directory is over 256 MiB")
	ErrBadPath     = errors.New("archive: refused path")
)

type Entry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest travels beside the sealed object (§8.2).
type Manifest struct {
	V           int     `json:"v"`
	Op          string  `json:"op"`
	Incarnation string  `json:"incarnation"`
	Plain       string  `json:"plain"`
	Sealed      string  `json:"sealed"`
	Bytes       int64   `json:"bytes"`
	Entries     []Entry `json:"entries"`
	SealedKey   string  `json:"sealed_key"`
	Chunk       int     `json:"chunk"`
}

type item struct {
	rel, abs string
	info     fs.FileInfo
}

// walk lists the directory in sorted path order, refusing anything that
// is not a regular file or a directory and excluding the marker.
func walk(filesDir, envPath string) ([]item, error) {
	var items []item
	if _, err := os.Lstat(filesDir); err == nil {
		err := filepath.WalkDir(filesDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if p == filesDir {
				return nil
			}
			rel := filepath.ToSlash(strings.TrimPrefix(p, filesDir+string(filepath.Separator)))
			if rel == MarkerName {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() && !info.IsDir() {
				return fmt.Errorf("%w: %s", ErrSpecialFile, rel)
			}
			items = append(items, item{rel: FilesPrefix + rel, abs: p, info: info})
			return nil
		})
		if err != nil {
			return nil, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if envPath != "" {
		if info, err := os.Lstat(envPath); err == nil {
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("%w: %s", ErrSpecialFile, EnvEntry)
			}
			items = append(items, item{rel: EnvEntry, abs: envPath, info: info})
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].rel < items[j].rel })
	return items, nil
}

// digestWriter hashes the plaintext tar as it streams and counts bytes
// against the cap.
type capWriter struct {
	w     io.Writer
	h     interface{ io.Writer; Sum([]byte) []byte }
	n     int64
	limit int64
}

func (c *capWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	if c.n > c.limit {
		return 0, ErrOverCap
	}
	c.h.Write(p)
	return c.w.Write(p)
}

func digestString(h interface{ Sum([]byte) []byte }) string {
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// Build writes the archive (tar then zstd) to w and returns the plaintext
// digest, the entry list and the content byte count. Owners and times are
// zeroed, modes kept, so equal content gives equal plaintext (§8.1). The
// files directory's entries live under "files/" and <host>.env is "env", in
// separate namespaces, so an application file or directory named "env" is
// carried as "files/env" and can never collide with the overlay.
func Build(filesDir, envPath string, w io.Writer) (plain string, entries []Entry, bytes int64, err error) {
	items, err := walk(filesDir, envPath)
	if err != nil {
		return "", nil, 0, err
	}
	zw, err := zstd.NewWriter(w)
	if err != nil {
		return "", nil, 0, err
	}
	cw := &capWriter{w: zw, h: sha256.New(), limit: Cap + 64<<10} // tar headers are not content; a small allowance over the content cap
	tw := tar.NewWriter(cw)
	for _, it := range items {
		hdr := &tar.Header{Name: it.rel, Mode: int64(it.info.Mode().Perm()), Format: tar.FormatPAX}
		if it.info.IsDir() {
			hdr.Typeflag = tar.TypeDir
			hdr.Name += "/"
		} else {
			hdr.Typeflag = tar.TypeReg
			hdr.Size = it.info.Size()
			bytes += it.info.Size()
			if bytes > Cap {
				return "", nil, 0, ErrOverCap
			}
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return "", nil, 0, err
		}
		if hdr.Typeflag == tar.TypeReg {
			f, err := os.Open(it.abs)
			if err != nil {
				return "", nil, 0, err
			}
			fh := sha256.New()
			n, err := io.Copy(io.MultiWriter(tw, fh), io.LimitReader(f, hdr.Size))
			f.Close()
			if err != nil {
				return "", nil, 0, err
			}
			if n != hdr.Size {
				return "", nil, 0, fmt.Errorf("archive: %s changed while archiving", it.rel)
			}
			entries = append(entries, Entry{Path: it.rel, Size: n, SHA256: digestString(fh)})
		}
	}
	if err := tw.Close(); err != nil {
		return "", nil, 0, err
	}
	if err := zw.Close(); err != nil {
		return "", nil, 0, err
	}
	return digestString(cw.h), entries, bytes, nil
}

// PlainDigest is Build's plaintext digest without compression or sealing:
// the baseline the source records at `stopped` before any archive exists
// (§8.3), and the comparison every recovery makes.
func PlainDigest(filesDir, envPath string) (plain string, bytes int64, entries int, err error) {
	plain, es, n, err := Build(filesDir, envPath, io.Discard)
	if err != nil {
		return "", 0, 0, err
	}
	return plain, n, len(es), nil
}

// Extract writes an opened archive into filesDir and envPath, refusing
// anything a tar could smuggle: absolute paths, "..", links and devices,
// and two entries naming one destination (a replayed or crafted archive).
func Extract(r io.Reader, filesDir, envPath string) error {
	zr, err := zstd.NewReader(r)
	if err != nil {
		return err
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	seen := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(hdr.Name, "/")
		if name == "" || filepath.IsAbs(name) || name != filepath.ToSlash(filepath.Clean(name)) || strings.HasPrefix(name, "../") || name == ".." || strings.Contains(name, "/../") {
			return fmt.Errorf("%w: %q", ErrBadPath, hdr.Name)
		}
		var dst string
		switch {
		case name == EnvEntry:
			if hdr.Typeflag != tar.TypeReg || envPath == "" {
				return fmt.Errorf("%w: %q", ErrBadPath, hdr.Name)
			}
			dst = envPath
		case strings.HasPrefix(name, FilesPrefix) && len(name) > len(FilesPrefix):
			dst = filepath.Join(filesDir, filepath.FromSlash(strings.TrimPrefix(name, FilesPrefix)))
		default:
			return fmt.Errorf("%w: %q is outside files/ and env", ErrBadPath, hdr.Name)
		}
		if seen[dst] {
			return fmt.Errorf("%w: %q named twice", ErrBadPath, hdr.Name)
		}
		seen[dst] = true
		switch hdr.Typeflag {
		case tar.TypeDir:
			// created writable, so children can land; the exact mode is
			// restored after every entry is written (modes below)
			if err := os.MkdirAll(dst, 0o700); err != nil {
				return err
			}
			modes = append(modes, modeFix{dst, fs.FileMode(hdr.Mode).Perm()})
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, fs.FileMode(hdr.Mode).Perm())
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return err
			}
			if err := f.Sync(); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
			// the umask applied at OpenFile; the archived mode is exact (§8.1)
			if err := os.Chmod(dst, fs.FileMode(hdr.Mode).Perm()); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%w: %s", ErrSpecialFile, hdr.Name)
		}
	}
}

type modeFix struct {
	path string
	mode fs.FileMode
}

// restoreModes sets directory modes deepest first, after their contents
// exist, so a read-only directory (0555) is reconstructed exactly without
// blocking its own extraction.
func restoreModes(fixes []modeFix) error {
	sort.Slice(fixes, func(i, j int) bool { return len(fixes[i].path) > len(fixes[j].path) })
	for _, m := range fixes {
		if err := os.Chmod(m.path, m.mode); err != nil {
			return err
		}
	}
	return nil
}

// Verify is T5 (§7.3): it opens the sealed object with priv, streams the
// tar out of zstd and checks everything the manifest promised: the
// plaintext digest, every entry's path, size and sha256, the entry types
// (regular files and directories only), and the uncompressed cap. It
// writes nothing and returns the first mismatch.
func Verify(sealed io.Reader, m Manifest, priv *ecdh.PrivateKey, b appconfig.Binding) error {
	if m.Sealed == "" || m.SealedKey == "" {
		return errors.New("archive: manifest carries no sealed digest or key")
	}
	sealedHash := sha256.New()
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := Open(io.TeeReader(sealed, sealedHash), m.SealedKey, priv, b, pw)
		pw.CloseWithError(err)
		done <- err
	}()
	// Every return, early or late, breaks the pipe so the producer's next
	// write fails and the goroutine exits, then waits for it: a Verify
	// that returned on an early mismatch would otherwise leave Open
	// blocked on the pipe for the rest of the archive (round-5 finding 12).
	defer func() { pr.CloseWithError(errVerifyAborted); <-done }()
	zr, err := zstd.NewReader(pr)
	if err != nil {
		return err
	}
	defer zr.Close()
	// h hashes the DECODED tar stream: that is what Build's capWriter
	// hashed (it sits between tar.Writer and the zstd writer, trailer
	// included), so Plain is the same bytes on both sides (round-4
	// finding 8). Hashing the compressed stream would never match.
	h := sha256.New()
	tr := tar.NewReader(io.TeeReader(zr, h))
	want := map[string]Entry{}
	for _, e := range m.Entries {
		want[e.Path] = e
	}
	var bytes int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
		default:
			return fmt.Errorf("%w: %s", ErrSpecialFile, hdr.Name)
		}
		e, ok := want[hdr.Name]
		if !ok || e.Size != hdr.Size {
			return fmt.Errorf("archive: entry %q not in the manifest or its size differs", hdr.Name)
		}
		fh := sha256.New()
		n, err := io.Copy(fh, tr)
		if err != nil {
			return err
		}
		bytes += n
		if bytes > Cap {
			return ErrOverCap
		}
		if digestString(fh) != e.SHA256 {
			return fmt.Errorf("archive: entry %q digest differs", hdr.Name)
		}
		delete(want, hdr.Name)
	}
	// Drain: tar.Reader stops at the end-of-archive marker, so the trailer
	// blocks still have to reach h; then the pipe is read to EOF so Open's
	// TERMINAL result (the last chunk's authentication, the final-chunk
	// flag) becomes this read's error through CloseWithError. A Verify
	// that returned at tar EOF would trust an archive whose tail was never
	// authenticated.
	if _, err := io.Copy(h, zr); err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, pr); err != nil {
		return err
	}
	if len(want) != 0 {
		return fmt.Errorf("archive: %d manifest entries missing from the archive", len(want))
	}
	if got := digestString(h); got != m.Plain {
		return fmt.Errorf("archive: plaintext digest %s, manifest says %s", got, m.Plain)
	}
	if got := digestString(sealedHash); got != m.Sealed {
		return fmt.Errorf("archive: sealed digest %s, manifest says %s", got, m.Sealed)
	}
	return nil
}
```

(`Extract` declares `var modes []modeFix` before the loop and calls `restoreModes(modes)` on `io.EOF` before returning nil. `Verify`'s `h` hashes the decoded tar, trailer included, which is exactly what `Build`'s `capWriter` hashed, since `capWriter` sits between the `tar.Writer` and the zstd writer; `Verify` also checks `m.Sealed` over the sealed bytes it read and drains both streams to EOF so `Open`'s terminal authentication result is the verdict.) Tests added: `TestExtractPreservesModes` (a `0555` directory holding a `0400` file round-trips to exactly those modes; `PlainDigest` of the extracted tree equals the original) and `TestVerifyRefusesWhatTheManifestDoesNotPromise` (a correctly sealed archive with a manifest whose `Plain` is wrong, whose entry list lacks a file, whose entry sha256 differs, plus a hand-built sealed archive containing a symlink entry, one over the cap, one whose last sealed byte is flipped, one whose final chunk is cut off (these two return `Open`'s authentication error, never nil), one with a byte appended after the final chunk and one that is two valid archives concatenated (both `ErrSealed`, "data after the final chunk": the sealed digest of the whole object would differ, round-6 finding 6): each returns the named error; the good archive verifies, and a manifest whose `sealed` differs from the bytes is refused) and `TestVerifyReleasesTheProducerOnEarlyMismatch` (a three-chunk archive and a manifest whose first entry's size is wrong: `Verify` returns the entry error and `runtime.NumGoroutine()` returns to its baseline within a second; `errVerifyAborted` is the package-level sentinel the deferred close uses).

`seal.go`:

```go
package archive

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/carlosframework/platform/internal/appconfig"
)

// ChunkSize is the AES-GCM chunk (§8.2). Each chunk's nonce is its index;
// the last chunk is flagged in the additional data so a truncated stream
// fails to open.
const ChunkSize = 1 << 20

var ErrSealed = errors.New("archive: sealed object does not open")

func nonceFor(index uint64, last bool) ([]byte, []byte) {
	nonce := make([]byte, 12)
	binary.BigEndian.PutUint64(nonce[4:], index)
	aad := []byte{0}
	if last {
		aad[0] = 1
	}
	return nonce, aad
}

// Seal encrypts plain into w with a fresh data key and returns the data key
// sealed by appconfig.Seal (fresh ephemeral key and nonce there too) and
// the sha256 of what it wrote. Never deterministic.
func Seal(plain io.Reader, pub *ecdh.PublicKey, b appconfig.Binding, w io.Writer) (sealedKey, sealedSHA string, err error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return "", "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", "", err
	}
	h := sha256.New()
	out := io.MultiWriter(w, h)
	buf := make([]byte, ChunkSize)
	var index uint64
	for {
		n, rerr := io.ReadFull(plain, buf)
		last := rerr == io.EOF || rerr == io.ErrUnexpectedEOF
		if rerr != nil && !last {
			return "", "", rerr
		}
		nonce, aad := nonceFor(index, last)
		ct := gcm.Seal(nil, nonce, buf[:n], aad)
		var hdr [4]byte
		binary.BigEndian.PutUint32(hdr[:], uint32(len(ct)))
		if _, err := out.Write(hdr[:]); err != nil {
			return "", "", err
		}
		if _, err := out.Write(ct); err != nil {
			return "", "", err
		}
		index++
		if last {
			break
		}
	}
	sealedKey, err = appconfig.Seal(pub, b, key)
	if err != nil {
		return "", "", err
	}
	return sealedKey, digestString(h), nil
}

// Open reverses Seal into w. Any tampering, truncation or wrong binding
// returns ErrSealed and writes nothing further.
func Open(sealed io.Reader, sealedKey string, priv *ecdh.PrivateKey, b appconfig.Binding, w io.Writer) error {
	key, err := appconfig.Open(priv, b, sealedKey)
	if err != nil {
		return fmt.Errorf("%w: data key: %v", ErrSealed, err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	var index uint64
	for {
		var hdr [4]byte
		if _, err := io.ReadFull(sealed, hdr[:]); err != nil {
			return fmt.Errorf("%w: truncated before chunk %d", ErrSealed, index)
		}
		n := binary.BigEndian.Uint32(hdr[:])
		if n > ChunkSize+uint32(gcm.Overhead()) {
			return ErrSealed
		}
		ct := make([]byte, n)
		if _, err := io.ReadFull(sealed, ct); err != nil {
			return fmt.Errorf("%w: truncated in chunk %d", ErrSealed, index)
		}
		for _, last := range []bool{false, true} {
			nonce, aad := nonceFor(index, last)
			pt, err := gcm.Open(nil, nonce, ct, aad)
			if err != nil {
				continue
			}
			if _, err := w.Write(pt); err != nil {
				return err
			}
			if last {
				// The final chunk must end the stream: trailing ciphertext
				// would otherwise pass Verify against a manifest whose sealed
				// digest covers only this authenticated prefix (round-6
				// finding 6).
				var one [1]byte
				if _, err := io.ReadFull(sealed, one[:]); err != io.EOF {
					if err == nil {
						return fmt.Errorf("%w: data after the final chunk", ErrSealed)
					}
					return err
				}
				return nil
			}
			goto next
		}
		return fmt.Errorf("%w: chunk %d", ErrSealed, index)
	next:
		index++
	}
}
```

- [ ] **Step 4: Run tests to verify they pass**

Run: `nice -n 10 go test ./internal/moves/archive -count=1 && go build ./... && GOOS=darwin go build ./... && GOOS=windows go build ./...`
Expected: PASS, builds clean.

- [ ] **Step 5: Commit**

```bash
git add go.mod go.sum internal/moves/archive
git commit -m "moves/archive: the deterministic tar+zstd files archive, sealed by the config keypair (§8)

Adds github.com/klauspost/compress (zstd), the series' one new dependency.

Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>"
```

---

### Task 7b: Held-row render, materialization and the strict next spawn

Moved here from Plan 2 (its Tasks 4 and 7) because T3, T7 and S2 need the real thing, not scaffolding (round-3 review).

**Files:**
- Create: `internal/appconfig/renderheld.go`, `internal/appconfig/renderheld_test.go`, `internal/release/materializeheld.go`, `internal/release/materializeheld_test.go`
- Modify: `internal/activator/backend_exec.go` (`Strict`, `prepareStrict`, `NextSpawnStrict`, the strict spawn path at `spawnInCgroup`), `internal/activator/backend_exec_test.go`, `internal/appconfig/instances.go` (`LoadMergedHostVersions`), `internal/release/adopt.go` (`StageBlocked` exported), `internal/host/agent.go` (`carlos adopt --stage-only` calls `release.ServeHeldStageRequests` with `heldStageAuthority`), `internal/host/heldstage.go`, `internal/host/heldstage_test.go`

**Interfaces:**
- `appconfig.LoadMergedHostVersions(ctx, s release.Store, acct, app, envName, host string) (*Manifest, MergedVersions, error)` with `MergedVersions{Default, Environment, Overlay string}`: the same three reads `LoadMergedHost` and `LoadMerged` make (`instances.go:202`, `environments.go:169`), through `getIfExistsAtETag` (`store.go:65`) so the etag of each object actually merged is returned with the bytes; `LoadMergedHost` becomes a wrapper that discards all but the overlay etag (behaviour unchanged, its tests untouched). A later independent read could not establish which versions were rendered (round-4 finding 12), so this is the one loader `RenderHeld` and T3 use.
- `appconfig.RenderHeld(ctx, s release.Store, priv *ecdh.PrivateKey, dataDir string, rt registry.Route, op string, box string) (HeldRender, error)` with `HeldRender{Path, SHA256 string; BundleETags map[string]string; OverlayETag string}` (`BundleETags` = `{"default": v.Default, "environment": v.Environment}`, `OverlayETag` = `v.Overlay`): `LoadMergedHostVersions(ctx, s, acct, app, rt.Environment, rt.Host)`, rendered through the same file writer `syncExecHost` uses (the file-writing half extracted into `renderExecConfig(rt, m, key, priv, dataDir) (path string, changed bool, err error)` and called from both), written whether or not it changed, and a move-bound ack through `WriteConfigAck` with three additive `ConfigAck` fields: `MoveOp string \`json:"move_op,omitempty"\``, `FileSHA256 string \`json:"file_sha256,omitempty"\``, `BundleETags map[string]string \`json:"bundle_etags,omitempty"\``. `SyncExec` keeps skipping non-ready rows (`execRouteBase`), so the two never race on one file.
- `release.MaterializeHeld(ctx, s Store, optDir string, rt registry.Route, version string) (*Manifest, error)`: `ensureStaged(ctx, s, optDir, RouteAccount(rt), rt.App, version, rt.Host)` (`adopt.go:1372`) then `PointLive(optDir, host, acct, version, app)` (`versions.go:267`, already exported), no restart, no bake-hold check: a held row runs exactly the pinned release. When this process cannot write `optDir` (classified by main's own `stageBlocked`, `adopt.go:256`: `EROFS`, `EPERM`, `EACCES`; `ProtectSystem=strict` answers a write with `EROFS`, which is **not** `fs.ErrPermission`, round-5 finding 5; exported in this task as `release.StageBlocked(err error) bool`; the edge unit writes only `/data` and `/run/carlos`, `carlos-edge.service:35-37`), it returns `release.ErrStageBlocked` wrapping the cause, so the caller relays instead of failing (Task 11's T7, round-4 finding 6). `release.HeldStageRequest{Account, App, Host, Version, Op, Box string}` and `release.ServeHeldStageRequests(ctx, s Store, optDir, dataDir string, authorize func(HeldStageRequest) error) error` is the root side of that relay (round-5 finding 2). For every `<dataDir>/moves/held-stage/<name>.json` it (1) decodes the request and **validates every component before any filesystem effect**: `Host == <name>` and `ValidHostName(Host)` (letters, digits, `.` and `-` only: no `/`, no `..`, no NUL), `ValidAccount(Account)`, `ValidApp(App)`, `ValidVersion(Version)` (`versions.go:69`), `Op != ""`, `Box != ""`; a request failing any of these is removed with a log line and never joined into a path; (2) calls `authorize(req)` and on error removes the request with a log line; (3) runs `MaterializeHeld` and writes `<dataDir>/moves/held-staged/<host>.json` (`{version, op, at}`), then removes the request. `authorize` is the host package's closure `heldStageAuthority(reg *registry.Registry, store release.Store, box string)` (`internal/host/heldstage.go`; `release` never imports `hostclaim`): it reads the registry row for `req.Host` **when one exists** and requires `hold_op == req.Op` (Task 12) and the route's account and app equal to the request's (during `preparing` the target has no row yet: Plan 2's flip creates it, so an absent row is accepted and a row held by another op refuses; round-6 finding 3); reads the claim (`hostclaim.Read`) and requires `Op.ID == req.Op`, `Op.Kind` in `{KindMoving, KindLanding}`, `Op.Intent["target"] == req.Box` and `req.Box == box` (this box); and requires `req.Version` equal to the **source report's `Release`** (`moves.SourceReport.Release`, Task 11: the source's `release.LiveVersion(optDir, host)`, published every round; the producer of the pinned release's identity during `preparing`, which Plan 2's cut admission copies into `Move.Inputs.Release`), read from `SourceReportKey` in the deployment bucket; a missing report, an empty `Release` or any other mismatch is `ErrStaleHeldStage`. So a request queued for operation A cannot run after A is aborted or replaced: the claim no longer names A, and `live/<host>` is never repointed to A's build. `carlos adopt --stage-only` (the root pass `carlos-stage.service` runs when `/data/stage-requested` changes, `agent.go:3606`) calls it after its release adoption, with `heldStageAuthority`. There is no `pub` parameter: `ensureStaged` (`adopt.go:1372`) is main's own staging step and verifies what the adopt pass verifies at that layer. `release.LiveVersion(optDir, host string) (string, error)` **already exists on main** (`versions.go:290`) and is reused: it reads the `live/<host>` symlink's target version (readable from the sandboxed agent), which is the proof T7 trusts; the ack file is only a hint.
- `ExecBackend.Strict func(host string) bool` (when true the spawn uses `b.prepareStrict(host, limit)` then `Start(cmd)` on what it returns, keeping it for the process's life and running `KillAndEmpty(ctx)` then `Close()` on exit; a failure refuses the spawn with `ErrStrictRequired`). `prepareStrict func(host string, limit cgroup.Limit) (strictProc, error)` is an unexported seam with `strictProc interface{ Start(*exec.Cmd) error; KillAndEmpty(context.Context) error; Close() error }`, which `*cgroup.Prepared` satisfies on every build (`strict_linux.go:233-371`, `strict_other.go:15-18`); nil → `b.Cgroups.PrepareStrict`, and a nil `Cgroups` under `Strict` is `ErrStrictRequired`. `Cgroups` stays the concrete `*cgroup.Manager` (`backend_exec.go:100`): tests replace the seam, never the field (round-4 finding 2). `(b *ExecBackend) NextSpawnStrict(host string) moves.Check` (`moves.Check` is Task 1's; S2: OK when `Strict(host)` and cgroup v2 delegation is present, `cgroup.Manager.Root() != ""`, and `PrepareStrict` is supported on this build). The host package sets `eb.Strict` from the hold view (a host whose record has a move in flight and the switch on); off → never strict, today's behaviour.

Tests: `RenderHeld` writes the file for a `landing` row `SyncExec` would skip and the ack carries `move_op`, the sha256 and the bundle etags, which equal the etags the dir store reports for the fixture's default and environment objects; a second call with no change still writes an ack. `MaterializeHeld` stages the pinned version into a temp `optDir` and points `live/<host>` at it, never at the channel head; with the `materializeHeldStage` seam (a package variable `= ensureStaged`, replaced by the test) failing with `&os.PathError{Err: syscall.EROFS}`, and separately `EACCES`, it returns `ErrStageBlocked` and writes nothing (the `chmod` fixture is gone: it tested discretionary permissions, not a read-only mount). `TestServeHeldStageRequestsRefusesStaleAndTraversal`: a request whose op the claim no longer names → removed, `live/<host>` untouched; a request whose `Host` is `../x`, or does not match its file name → removed before any path join (a `release.Store` fake records no reads); the happy path materializes, acks and removes; `LiveVersion` reads the result. `heldStageAuthority`'s own test covers each refused field. `TestSpawnUnderAMoveIsStrictOrRefused` (the `prepareStrict` seam returning an error → `Start` returns `ErrStrictRequired` and spawns nothing; the seam returning a recording `strictProc` → `Start` is called on it and `KillAndEmpty` then `Close` on exit; with `Strict` false the plain path runs as today).

- [ ] **Steps 1 to 5**. Commit: `git commit -m "appconfig.RenderHeld, release.MaterializeHeld, strict spawns under a move (§9.1, §9.2, §5.3)" ...`

---

### Task 8: Timers snapshot and the canonical digest

**Files:**
- Create: `internal/moves/timers.go`, `internal/moves/timers_test.go`

**Interfaces:**
- Consumes: `registry.Timer{Host, Name, Kind, Spec, Path string; NextAt, LastAt int64; LastStatus string; LastMs int64; Attempts int; CreatedAt, DueAt int64; Registration string}`.
- Produces: `moves.TimersSnapshot{V int; Host string; Rows []registry.Timer; TakenAt time.Time}` with `Encode() ([]byte, error)` (registration included, so `json:"-"` on the registry type is bypassed by a wire struct), `moves.DecodeTimers([]byte) (TimersSnapshot, error)`, `moves.TimersDigest(rows []registry.Timer) string` (sha256 over the canonical form of **active** rows: every schedule-kind row, and once-timers whose `LastStatus` is empty or whose `NextAt != 0`; completed once-timers, those with `NextAt == 0 && LastStatus != ""`, are history and excluded, §9.4 "the runner's own prune"); `moves.ActiveTimers(rows) []registry.Timer`.

- [ ] **Step 1: Write the failing test**

```go
package moves

import (
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// §9.4: the digest covers active rows and their bookkeeping and excludes
// disposable history, so the runner's daily prune of completed
// once-timers never changes what a clean recovery compares (joint N14).
func TestTimersDigestIgnoresCompletedOnceTimers(t *testing.T) {
	sched := registry.Timer{Host: "h", Name: "nightly", Kind: "schedule", Spec: "0 2 * * *", Path: "/n", NextAt: 100, DueAt: 100, Attempts: 1, Registration: "r1"}
	pending := registry.Timer{Host: "h", Name: "send-later", Kind: "once", Path: "/s", NextAt: 200, DueAt: 200, Registration: "r2"}
	done := registry.Timer{Host: "h", Name: "sent", Kind: "once", Path: "/s", NextAt: 0, LastAt: 50, LastStatus: "200", Registration: "r3"}
	d1 := TimersDigest([]registry.Timer{sched, pending, done})
	d2 := TimersDigest([]registry.Timer{pending, sched})
	if d1 != d2 {
		t.Fatal("history or order changed the digest")
	}
	moved := pending
	moved.Attempts = 1
	if TimersDigest([]registry.Timer{sched, moved}) == d1 {
		t.Fatal("bookkeeping on an active row is part of the digest")
	}
	if n := len(ActiveTimers([]registry.Timer{sched, pending, done})); n != 2 {
		t.Fatalf("active = %d", n)
	}
	snap := TimersSnapshot{V: 1, Host: "h", Rows: []registry.Timer{sched, pending, done}}
	b, err := snap.Encode()
	if err != nil {
		t.Fatal(err)
	}
	back, err := DecodeTimers(b)
	if err != nil || len(back.Rows) != 3 || back.Rows[0].Registration != "r1" {
		t.Fatalf("round trip lost the registration: %+v %v", back, err)
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `nice -n 10 go test ./internal/moves -run TestTimersDigest -count=1`
Expected: FAIL, `undefined: TimersDigest`.

- [ ] **Step 3: Write minimal implementation**

```go
package moves

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// timerWire is registry.Timer with the registration on the wire: the
// snapshot carries it so ReplaceTimers can preserve it (§9.4).
type timerWire struct {
	Host, Name, Kind, Spec, Path string
	NextAt, LastAt               int64
	LastStatus                   string
	LastMs                       int64
	Attempts                     int
	CreatedAt, DueAt             int64
	Registration                 string
}

func toWire(t registry.Timer) timerWire {
	return timerWire{t.Host, t.Name, t.Kind, t.Spec, t.Path, t.NextAt, t.LastAt, t.LastStatus, t.LastMs, t.Attempts, t.CreatedAt, t.DueAt, t.Registration}
}

func fromWire(w timerWire) registry.Timer {
	return registry.Timer{Host: w.Host, Name: w.Name, Kind: w.Kind, Spec: w.Spec, Path: w.Path, NextAt: w.NextAt, LastAt: w.LastAt, LastStatus: w.LastStatus, LastMs: w.LastMs, Attempts: w.Attempts, CreatedAt: w.CreatedAt, DueAt: w.DueAt, Registration: w.Registration}
}

// TimersSnapshot is the timers table for one host as carried (§6.2, §9.4).
type TimersSnapshot struct {
	V       int              `json:"v"`
	Host    string           `json:"host"`
	Rows    []registry.Timer `json:"-"`
	TakenAt time.Time        `json:"taken_at"`
}

type timersWire struct {
	V       int         `json:"v"`
	Host    string      `json:"host"`
	Rows    []timerWire `json:"rows"`
	TakenAt time.Time   `json:"taken_at"`
}

func (s TimersSnapshot) Encode() ([]byte, error) {
	w := timersWire{V: 1, Host: s.Host, TakenAt: s.TakenAt}
	for _, r := range s.Rows {
		w.Rows = append(w.Rows, toWire(r))
	}
	return json.Marshal(w)
}

func DecodeTimers(b []byte) (TimersSnapshot, error) {
	var w timersWire
	if err := json.Unmarshal(b, &w); err != nil {
		return TimersSnapshot{}, fmt.Errorf("moves: timers snapshot: %w", err)
	}
	s := TimersSnapshot{V: w.V, Host: w.Host, TakenAt: w.TakenAt}
	for _, r := range w.Rows {
		s.Rows = append(s.Rows, fromWire(r))
	}
	return s, nil
}

// ActiveTimers drops disposable history: a once-timer that has fired and
// has no next occurrence. Everything else is acknowledged state (INV-2).
func ActiveTimers(rows []registry.Timer) []registry.Timer {
	var out []registry.Timer
	for _, t := range rows {
		if t.Kind == "once" && t.NextAt == 0 && t.LastStatus != "" {
			continue
		}
		out = append(out, t)
	}
	return out
}

// TimersDigest is the canonical digest a clean recovery compares (§9.4):
// active rows, sorted by name then kind, every bookkeeping column.
func TimersDigest(rows []registry.Timer) string {
	active := ActiveTimers(rows)
	sort.Slice(active, func(i, j int) bool {
		if active[i].Name != active[j].Name {
			return active[i].Name < active[j].Name
		}
		return active[i].Kind < active[j].Kind
	})
	h := sha256.New()
	for _, t := range active {
		b, _ := json.Marshal(toWire(t))
		h.Write(b)
		h.Write([]byte{'\n'})
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}
```

- [ ] **Step 4: Run test to verify it passes**

Run: `nice -n 10 go test ./internal/moves -count=1`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/moves/timers.go internal/moves/timers_test.go
git commit -m "moves: the timers snapshot and the canonical digest (§9.4)

Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>"
```

---

### Task 9: The launch report and `ExecBackend.LaunchEnvironment`

**Files:**
- Create: `internal/moves/envreport.go`, `internal/moves/envreport_test.go`
- Modify: `internal/activator/backend_exec.go` (export `LaunchEnvironment`), `internal/activator/backend_exec_test.go` (one test)

**Interfaces:**
- Produces: `moves.ReportKeyFromSecrets(secretsKeyB64 string) ([]byte, error)` (HKDF-SHA256 over the raw private key bytes, info `"carlos-move-env-report-v1"`); `moves.EnvReport{V int; Vars map[string]string; Digest string}`; `moves.ReportEnv(key []byte, env map[string]string) EnvReport` (each value HMAC-SHA256 under key, hex; `Digest` the sha256 of the sorted `name=mac` lines); `moves.Class(name string) string` returning `"region" | "layout" | "advisory" | "box" | "equal"` (`LayoutVars` is `CARLOS_CONTROL_SOCKET` alone; `AdvisoryVars` is `CARLOS_PURGE`); `moves.CompareEnv(source, target EnvReport, flatLayout bool) []EnvDiff` with `EnvDiff{Name, Kind string}` (kinds: `missing`, `extra`, `differs`, `region-missing`, `region-same`, `layout-missing`, `layout-present`, `advisory-differs`; `(EnvDiff).Note() bool` is true for `advisory-differs` alone, the one kind T3 records without failing); `moves.RegionVar = "CARLOS_REGION"`, `LayoutVars = {"CARLOS_CONTROL_SOCKET", "CARLOS_PURGE"}`, `BoxVars = {"INVOCATION_ID", "JOURNAL_STREAM", "HOSTNAME", "PWD", "OLDPWD", "SHLVL", "_"}`.
- `(b *ExecBackend) LaunchEnvironment(rt registry.Route) (env map[string]string, shadowed []string, err error)`: `childEnv(instanceEnv(rt))` plus the agent-owned variables `Start` adds, decoded back into a map, and `shadowed`, the sorted names present in both the rendered configuration file and the instance's own `<host>.env` (the override `mergeEnv(cfgEnv, ownEnv)` applies at `backend_exec.go:1183`: spec §7.3 T3's "a `<host>.env` variable that shadows a rendered one is reported", collected here because this is the only layer that sees both files, round-6 finding 7; `instanceEnv`'s two reads are extracted into `instanceEnvParts(rt) (cfgEnv, ownEnv map[string]string, err error)` so the composition is unchanged) (the composed launch environment, codex R2-8).

- [ ] **Step 1: Write the failing tests**

```go
package moves

import "testing"

func TestEnvReportRevealsNamesAndEqualityOnly(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	src := ReportEnv(key, map[string]string{"DATABASE_URL": "sqlite:a", "CARLOS_REGION": "ie", "CARLOS_CONTROL_SOCKET": "/run/x", "INVOCATION_ID": "1", "SECRET": "s3"})
	if src.Vars["SECRET"] == "s3" || len(src.Vars["SECRET"]) != 64 {
		t.Fatal("a value leaked or the mac is not hex sha256")
	}
	same := ReportEnv(key, map[string]string{"DATABASE_URL": "sqlite:a", "CARLOS_REGION": "uk", "CARLOS_CONTROL_SOCKET": "/run/y", "INVOCATION_ID": "2", "SECRET": "s3"})
	if diffs := CompareEnv(src, same, true); len(diffs) != 0 {
		t.Fatalf("a matching target reported %v", diffs)
	}
	// Region must differ; layout vars are present iff flat provides them;
	// box vars are never compared; everything else equal.
	sameRegion := ReportEnv(key, map[string]string{"DATABASE_URL": "sqlite:a", "CARLOS_REGION": "ie", "CARLOS_CONTROL_SOCKET": "/run/y", "SECRET": "s3"})
	diffs := CompareEnv(src, sameRegion, true)
	if len(diffs) != 1 || diffs[0].Name != "CARLOS_REGION" || diffs[0].Kind != "region-same" {
		t.Fatalf("same region: %v", diffs)
	}
	noRegion := ReportEnv(key, map[string]string{"DATABASE_URL": "sqlite:a", "CARLOS_CONTROL_SOCKET": "/run/y", "SECRET": "s3"})
	if diffs := CompareEnv(src, noRegion, true); len(diffs) != 1 || diffs[0].Kind != "region-missing" {
		t.Fatalf("missing region: %v", diffs)
	}
	// the layout variable absent from both: still required of a flat landing
	srcNoLayout := ReportEnv(key, map[string]string{"DATABASE_URL": "sqlite:a", "CARLOS_REGION": "ie"})
	if diffs := CompareEnv(srcNoLayout, ReportEnv(key, map[string]string{"DATABASE_URL": "sqlite:a", "CARLOS_REGION": "uk"}), true); len(diffs) != 1 || diffs[0].Name != "CARLOS_CONTROL_SOCKET" || diffs[0].Kind != "layout-missing" {
		t.Fatalf("layout name absent from both: %v", diffs)
	}
	// CARLOS_PURGE is advisory (set iff the box has a cache): a presence
	// difference is a note, never a failure; main omits the variable on a
	// box without a cache (backend_exec.go:1016), so neither example above
	// carries it and they compare clean.
	purge := ReportEnv(key, map[string]string{"DATABASE_URL": "sqlite:a", "CARLOS_REGION": "uk", "CARLOS_CONTROL_SOCKET": "/run/y", "SECRET": "s3", "CARLOS_PURGE": "header"})
	if diffs := CompareEnv(src, purge, true); len(diffs) != 1 || diffs[0].Name != "CARLOS_PURGE" || diffs[0].Kind != "advisory-differs" || !diffs[0].Note() {
		t.Fatalf("purge presence: %v", diffs)
	}
	drift := ReportEnv(key, map[string]string{"DATABASE_URL": "sqlite:b", "CARLOS_REGION": "uk", "EXTRA": "x"})
	kinds := map[string]string{}
	for _, d := range CompareEnv(src, drift, false) {
		kinds[d.Name] = d.Kind
	}
	if kinds["DATABASE_URL"] != "differs" || kinds["SECRET"] != "missing" || kinds["EXTRA"] != "extra" || kinds["CARLOS_CONTROL_SOCKET"] != "" {
		t.Fatalf("drift: %v", kinds)
	}
	if ReportEnv([]byte("another-key-another-key-another!"), map[string]string{"SECRET": "s3"}).Vars["SECRET"] == src.Vars["SECRET"] {
		t.Fatal("the mac does not depend on the key")
	}
	if src.Digest == "" || src.Digest == same.Digest {
		t.Fatal("digest")
	}
}
```

And in `internal/activator/backend_exec_test.go`:

```go
func TestLaunchEnvironmentComposesTheSpawnEnvironment(t *testing.T) {
	// Built the way this file's spawn tests build theirs (grep ExecBackend{
	// in backend_exec_test.go; there is no shared fixture helper on main).
	b := &ExecBackend{DataDir: t.TempDir(), Region: "ie"} // Cache nil: no purge channel on this box
	rt := registry.Route{Host: "a.go.example.com", Socket: filepath.Join(b.DataDir, "a.sock")}
	os.WriteFile(filepath.Join(b.DataDir, rt.Host+".env"), []byte("MINE=1\nCARLOS_ADMIN_TOKEN=t\nCARLOS_PURGE=header\nCARLOS_REGION=fake\n"), 0o600)
	t.Setenv("CARLOS_SECRETS_KEY", "never")
	t.Setenv("UNRELATED", "yes")
	// The rendered configuration file (the path instanceEnv reads first)
	// renders MINE=0; the instance's own .env overrides it, so MINE is
	// reported as shadowed (spec §7.3 T3).
	writeRenderedConfig(t, b, rt, "MINE=0\nFROM_CONFIG=c\n") // this file's helper for the config env file instanceEnv reads
	env, shadowed, err := b.LaunchEnvironment(rt)
	if err != nil {
		t.Fatal(err)
	}
	if len(shadowed) != 1 || shadowed[0] != "MINE" || env["FROM_CONFIG"] != "c" {
		t.Fatalf("shadowed %v env %v", shadowed, env)
	}
	if env["MINE"] != "1" || env["UNRELATED"] != "yes" || env["CARLOS_SECRETS_KEY"] != "" || env["CARLOS_ADMIN_TOKEN"] != "t" {
		t.Fatalf("launch env: %v", env)
	}
	// The agent-owned layer, exactly as agentOwnedVars composes it: the
	// tenant's region and purge values are overridden or removed.
	if env["CARLOS_REGION"] != "ie" || env["CARLOS_CONTROL_SOCKET"] != rt.Socket+".control" {
		t.Fatalf("agent-owned vars: %v", env)
	}
	if _, ok := env["CARLOS_PURGE"]; ok {
		t.Fatal("CARLOS_PURGE survived on a box without a cache")
	}
	b.Cache = edge.NewCache(16, 1<<20)
	if env, _, _ = b.LaunchEnvironment(rt); env["CARLOS_PURGE"] != "header" {
		t.Fatalf("CARLOS_PURGE on a box with a cache: %v", env)
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `nice -n 10 go test ./internal/moves ./internal/activator -run 'TestEnvReport|TestLaunchEnvironment' -count=1`
Expected: FAIL, undefined symbols.

- [ ] **Step 3: Write minimal implementation**

`envreport.go`:

```go
package moves

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"sort"

	"golang.org/x/crypto/hkdf"
)

const RegionVar = "CARLOS_REGION"

var (
	// LayoutVars name a channel the flat layout always provides: present
	// on both sides of a flat move, values not compared (they are paths
	// on each box).
	LayoutVars = map[string]bool{"CARLOS_CONTROL_SOCKET": true}
	// AdvisoryVars follow a box fact (CARLOS_PURGE is set iff the box has
	// a response cache, backend_exec.go:1013-1016): a presence difference
	// is reported as a note, never a failure (round-4 finding 10).
	AdvisoryVars = map[string]bool{"CARLOS_PURGE": true}
	BoxVars    = map[string]bool{"INVOCATION_ID": true, "JOURNAL_STREAM": true, "HOSTNAME": true, "PWD": true, "OLDPWD": true, "SHLVL": true, "_": true}
)

// ReportKeyFromSecrets derives the report's HMAC key from
// CARLOS_SECRETS_KEY (HKDF-SHA256), so the report reveals names and
// equality only and only to boxes holding the deployment's key (§7.3).
func ReportKeyFromSecrets(secretsKeyB64 string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(secretsKeyB64)
	if err != nil {
		return nil, fmt.Errorf("moves: secrets key: %w", err)
	}
	key := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, raw, nil, []byte("carlos-move-env-report-v1")), key); err != nil {
		return nil, err
	}
	return key, nil
}

type EnvReport struct {
	V      int               `json:"v"`
	Vars   map[string]string `json:"vars"`
	Digest string            `json:"digest"`
}

// ReportEnv HMACs every value; Digest identifies the whole report.
func ReportEnv(key []byte, env map[string]string) EnvReport {
	r := EnvReport{V: 1, Vars: make(map[string]string, len(env))}
	names := make([]string, 0, len(env))
	for k, v := range env {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(k))
		mac.Write([]byte{0})
		mac.Write([]byte(v))
		r.Vars[k] = hex.EncodeToString(mac.Sum(nil))
		names = append(names, k)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, k := range names {
		fmt.Fprintf(h, "%s=%s\n", k, r.Vars[k])
	}
	r.Digest = "sha256:" + hex.EncodeToString(h.Sum(nil))
	return r
}

// Class is T3's variable class.
func Class(name string) string {
	switch {
	case name == RegionVar:
		return "region"
	case LayoutVars[name]:
		return "layout"
	case AdvisoryVars[name]:
		return "advisory"
	case BoxVars[name]:
		return "box"
	default:
		return "equal"
	}
}

// Note reports a diff T3 records without failing.
func (d EnvDiff) Note() bool { return d.Kind == "advisory-differs" }

type EnvDiff struct {
	Name, Kind string
}

// CompareEnv is T3: region must differ, layout variables must be present
// iff the flat layout provides them (value not compared), advisory
// variables report a presence difference as a note (EnvDiff.Note), box
// variables are not compared, everything else must be equal by HMAC. T3
// fails on any diff that is not a note.
func CompareEnv(source, target EnvReport, flatLayout bool) []EnvDiff {
	var diffs []EnvDiff
	seen := map[string]bool{}
	for name, s := range source.Vars {
		seen[name] = true
		tv, ok := target.Vars[name]
		switch Class(name) {
		case "region":
			if !ok {
				diffs = append(diffs, EnvDiff{name, "region-missing"}) // the target must set its own region
			} else if tv == s {
				diffs = append(diffs, EnvDiff{name, "region-same"})
			}
		case "layout":
			if flatLayout && !ok {
				diffs = append(diffs, EnvDiff{name, "layout-missing"})
			}
			if !flatLayout && ok {
				diffs = append(diffs, EnvDiff{name, "layout-present"})
			}
		case "advisory":
			if !ok {
				diffs = append(diffs, EnvDiff{name, "advisory-differs"})
			}
		case "box":
		default:
			if !ok {
				diffs = append(diffs, EnvDiff{name, "missing"})
			} else if tv != s {
				diffs = append(diffs, EnvDiff{name, "differs"})
			}
		}
	}
	for name := range target.Vars {
		if seen[name] {
			continue
		}
		switch Class(name) {
		case "equal":
			diffs = append(diffs, EnvDiff{name, "extra"})
		case "advisory":
			diffs = append(diffs, EnvDiff{name, "advisory-differs"})
		}
	}
	// layout names absent from BOTH reports are still checked: a flat
	// landing must provide every layout variable the flat layout provides
	for name := range LayoutVars {
		if _, inSrc := source.Vars[name]; inSrc {
			continue // handled above
		}
		if _, inTgt := target.Vars[name]; flatLayout && !inTgt {
			diffs = append(diffs, EnvDiff{name, "layout-missing"})
		}
	}
	sort.Slice(diffs, func(i, j int) bool { return diffs[i].Name < diffs[j].Name })
	return diffs
}
```

(`golang.org/x/crypto` is already a dependency; confirm with `grep x/crypto go.mod`.) In `backend_exec.go`, beside `childEnv`:

```go
// LaunchEnvironment is the composed environment the next Start of rt
// would spawn with: childEnv over agentOwnedVars over instanceEnv, the
// exact composition Start uses (backend_exec.go:1006, agentOwnedVars(rt,
// fileEnv, haveControl)), decoded back to a map. agentOwnedVars REMOVES
// tenant-provided CARLOS_CONTROL_SOCKET, CARLOS_PURGE and CARLOS_REGION
// when the agent does not provide them, so a report over mergeEnv alone
// would misstate the environment. haveControl is true: startChild calls
// edge.ListenControl for EVERY exec child (backend_exec.go:890; the strict
// path at prepare.go:121 too), and b.Control is the nested root-control
// client, which says nothing about the flat channel (round-4 finding 10),
// so before the spawn the honest composition is "the agent will bind it";
// a bind that fails at spawn is logged there and the probe's spawn-time
// check (Plan 3 Task 5) compares the actual outcome. CARLOS_PURGE follows
// b.Cache != nil exactly as agentOwnedVars does. The move's launch report
// (moves spec §7.3, codex R2-8) is computed over exactly this, so a
// target compares what would run, not a reconstruction of it.
func (b *ExecBackend) LaunchEnvironment(rt registry.Route) (map[string]string, []string, error) {
	cfgEnv, ownEnv, err := b.instanceEnvParts(rt)
	if err != nil {
		return nil, nil, err
	}
	var shadowed []string
	for k := range ownEnv {
		if _, rendered := cfgEnv[k]; rendered {
			shadowed = append(shadowed, k)
		}
	}
	sort.Strings(shadowed)
	fileEnv := mergeEnv(cfgEnv, ownEnv)
	out := map[string]string{}
	for _, kv := range childEnv(b.agentOwnedVars(rt, fileEnv, true)) {
		if i := strings.IndexByte(kv, '='); i > 0 {
			out[kv[:i]] = kv[i+1:]
		}
	}
	return out, shadowed, nil
}
```

There is no `controlAvailable`: `agentOwnedVars(rt, fileEnv, true)` is the pre-spawn composition, because every exec child gets a control-listener bind attempt (`startChild`, `backend_exec.go:890`; `prepare.go:121` for the strict path) and `b.Control` (`backend_exec.go:129`) is the nested root-control client, not the flat channel; Task 11's T3 records that the comparison is of the pre-spawn composition, and the probe's spawn-time check in Plan 3 Task 5 compares the actual one. The test asserts the removals: a tenant `<host>.env` that sets `CARLOS_REGION=fake` and `CARLOS_PURGE=header` is overridden or removed exactly as `Start` would (`CARLOS_REGION` = `b.Region`; `CARLOS_PURGE` absent when `b.Cache == nil` and `header` when it is set), `CARLOS_CONTROL_SOCKET` always present at `rt.Socket+".control"`, and a whole-layer omission is caught (a build with `agentOwnedVars` stubbed out fails the test). The test builds its `ExecBackend` the way `backend_exec_test.go`'s existing spawn tests build theirs (there is no `execBackendFixture` helper on main; grep `ExecBackend{` in that file and reuse its construction), once with `Cache` nil and once with a cache.

- [ ] **Step 4: Run tests to verify they pass**

Run: `nice -n 10 go test ./internal/moves ./internal/activator -count=1 -p 1`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/moves/envreport.go internal/moves/envreport_test.go internal/activator/backend_exec.go internal/activator/backend_exec_test.go
git commit -m "moves: the HMAC launch report and T3's comparison; activator: LaunchEnvironment (§7.3)

Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>"
```

---

### Task 10: The T11 budget

**Files:**
- Create: `internal/moves/budget.go`, `internal/moves/budget_test.go` (ported from `internal/sim/hostlife/budget_test.go` at 9c417aaa)

**Interfaces:**
- Produces: `moves.Rates{Cross, S3, Disk float64}` (MiB/s); `moves.CutEstimate{Stop, Checkpoint, Mirror, Archive, Render, Open, RestoreStaged, SnapshotBuild, Anchor, Verify, RestoreAttempt, Admit, FreshUpload, Probe, Settle float64}`; `moves.Estimate(dbMiB float64, r Rates) CutEstimate`; `(e CutEstimate) Fixed() float64`, `Attempt(i int) float64`, `AttemptsAdmitted(window float64) int`, `Total(attempts int) float64`; constants `CutWindowDefault = 120.0`, `OpenBudget = 5.0`, `ProbeAttemptsMax = 3`, `ProbeSeconds = 30.0`, `SettleSeconds = 20.0`, `AdmitSeconds = 2.0`, `MirrorBarMiB = 16.0`; `moves.ExampleRates = Rates{10, 250, 500}`.

- [ ] **Step 1: Write the failing test**

Port `TestReadinessBudget` from the model file verbatim into package `moves` with the exported names (`estimate` → `Estimate`, `exampleRates` → `ExampleRates`, `cutWindowDefault` → `CutWindowDefault`, `attemptsAdmitted` → `AttemptsAdmitted`, drop `fitsRev73`), keeping its assertions: a tiny instance admits 2 attempts in 120 s; the spec's 2 GiB example admits exactly 1 with 53.6 s fixed and a first attempt of 64.3 s (within 0.1 s); 2.5 GiB and the 3 GiB-at-200-MiB/s workload admit 0; never more than 3. Add:

```go
func TestBudgetTotalAndDeadline(t *testing.T) {
	e := Estimate(2048, ExampleRates)
	n := e.AttemptsAdmitted(CutWindowDefault)
	if n != 1 || math.Abs(e.Total(n)-117.9) > 0.1 {
		t.Fatalf("attempts %d total %.1f", n, e.Total(n))
	}
	// cut_deadline = cut_at + cut_budget − open_budget (§7.4).
	at := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	if d := CutDeadline(at, CutWindowDefault); !d.Equal(at.Add(115 * time.Second)) {
		t.Fatal(d)
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `nice -n 10 go test ./internal/moves -run 'TestReadinessBudget|TestBudgetTotal' -count=1`
Expected: FAIL, undefined.

- [ ] **Step 3: Write minimal implementation**

Port the model's `cutEstimate`, `estimate`, `fixed`, `attempt`, `attemptsAdmitted` with exported names and the doc comments trimmed to the operative rule (cite `internal/sim/hostlife/budget_test.go`); add:

```go
// Total prices the cut with n attempts.
func (e CutEstimate) Total(n int) float64 {
	t := e.Fixed()
	for i := 1; i <= n; i++ {
		t += e.Attempt(i)
	}
	return t
}

// OpenBudget is the target's open after the commit (§7.4).
const OpenBudget = 5.0

// CutDeadline is §7.4's one absolute deadline: cut_at + cut_budget −
// open_budget. Every phase before the commit checks it; the commit CAS is
// conditional on it.
func CutDeadline(cutAt time.Time, windowSeconds float64) time.Time {
	return cutAt.Add(time.Duration((windowSeconds - OpenBudget) * float64(time.Second)))
}
```

- [ ] **Step 4: Run test to verify it passes**

Run: `nice -n 10 go test ./internal/moves -count=1`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/moves/budget.go internal/moves/budget_test.go
git commit -m "moves: the T11 budget arithmetic, ported from the model (§7.3, §7.4)

Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>"
```

---

### Task 11: Readiness reports and `Ready`

**Files:**
- Create: `internal/moves/readiness.go`, `internal/moves/readiness_test.go`
- (The host side, `internal/host/movesreport.go`, `movesreport_test.go` and `movesreport_minio_test.go` with the `.amadan/ci.d/30-minio-contract` amendment, is **created and committed in Task 14**, which has the harness; this task's commit is the pure package alone, round-6 finding 8.)

**Interfaces:**
- Produces (pure): `moves.PutReplace(ctx, s release.Store, key string, body []byte) error`: `release.Store.Put` with an empty `ifMatch` is create-only (`store.go:38`), so a recurring object (a report, the console record) is written by `Get` for the current etag (absent → `""`), then `Put(key, body, etag)`, retrying once on `release.ErrCASConflict`; every mutable object the series writes to the deployment bucket goes through it (reports here, the console record in Task 12, the hold view's receipts ledger when it lives in a `release.Store`); `moves.Check` (Task 1's); `moves.TargetReport{V int; Box, Region string; MoveID string; At time.Time; Checks map[string]Check; Inputs provision.MoveInputs; AttemptsAdmitted int; CutBudgetS int; Rates Rates; Notes []string}`; check ids `T1 … T12` as constants `CheckProtocol = "T1"` etc.; `moves.SourceReport{V int; Box string; MoveID string; At time.Time; Env EnvReport; S1, S2 Check; FilesPlain string; Release string; Archive *ArchiveRef}` (`Release`: the source's live version, `release.LiveVersion(optDir, host)`, the pinned release T7 stages and `heldStageAuthority` checks, round-6 finding 3) with `ArchiveRef{ManifestKey, ManifestVersion, SealedKey, SealedVersion, Plain string}` (the versions the source's `PutVersionedAt` responses returned, Task 14's ledger `archive_versions`, published so T5 reads by exact version: round-4 finding 12); `moves.ReportFreshness = 10 * time.Minute`; `moves.Ready(roundDelta int64, bar int64, target *TargetReport, source *SourceReport, now time.Time) (ok bool, reason string)`; `(r TargetReport) Passing() (bool, string)`.
- Produces (host): `(w *movesWorker) writeSourceReport(ctx, s, rec, env map[string]string, filesPlain string, archive *moves.ArchiveRef) error`; `(w *movesWorker) targetReportPass(ctx, s release.Store, recs []provision.Record) error` run by the target region's box for every record whose `Move.To` is its placement: computes T1 (own `moves_protocol` vs floor), T2 (own `secrets_key_fp`, `appconfig.KeyFingerprint` of `CARLOS_SECRETS_KEY`'s public half, equals the console's `SecretsKeyFP` in `moves.ConsoleKey` = `control/moves-console.json`, which Task 12 has the console write at startup; no such object yet on main), T5 (the archive manifest and sealed object the source report's `Archive` names, read by exact version through `lease.VersionedStore`'s `GetVersion`/`OpenVersion` in the target's own bucket; a report without `Archive` fails T5 "the source has published no archive yet": `archive.Verify(sealed, manifest, priv, binding)` (Task 7) checks the plaintext digest, every entry's path, size and sha256, the entry types and the cap; the report records the manifest's `plain`), T6 (`diskBytes(dataDir())`: free ≥ 2×replica + archive + 2 GiB and resulting use < 85%), T8 (one hosting box publishes the target placement), T9 (`hostclaim.Read`: `KindMoving`, id, holder incarnation = `move.json`'s; this region and box in `touched`), T10 (`PutIfAbsent`/`DeleteVersion` of `moves/_lane/<id>` in the source bucket through `lease.VersionedStore`), T11 (`moves.Estimate` with **measured** rates, never the worked example: `moves.Rates` come from `moves.Measurements{Cross, S3, Disk MeasuredRate}` with `MeasuredRate{MiBPerS float64; At time.Time; Bytes int64}`; the target measures regional S3 by putting and getting a 16 MiB object under `moves/<host>/<id>/probe/` in its own bucket once per report and the disk by writing and reading a 64 MiB file under `<DataDir>/.moves/` with `O_DIRECT` where available, fsync otherwise; the cross-region rate comes from the source's receipts ledger, which Task 14 extends with `LastRoundBytes` and `LastRoundSeconds` of its most recent copying round (copied through the target bucket's region, so it is the path the cut uses), published in the source report as `source.cross_rate`; a measurement older than one hour, or missing, fails T11 with "no fresh rate measurement for <which>"; `CARLOS_MOVE_RATES` exists only as a test override and is refused outside tests (`testing.Testing()`)), T12 (`claim.QuietAfter[region]` passed), T3 (compose the flat held row's environment: `appconfig.LoadMergedHostVersions` (Task 7b) for the record's environment rendered to a temp config file, its `MergedVersions` recorded as `Inputs.BundleETags` and `Inputs.OverlayETag`, and the `shadowed` names `LaunchEnvironment` returns (carried `<host>.env` variables overriding the rendered configuration, spec §7.3 T3, Task 9) recorded in `TargetReport.Notes []string`, which `TestTargetReportPassFlagsEachCheck` asserts for a carried `.env` that overrides one rendered variable with no instance overlay present (round-6 finding 7), the carried `<host>.env` from the newest archive, the agent-owned variables, this process's inherited variables; `moves.CompareEnv`), T4 (for each store binding in the composed environment per `objstore.EnvNames`: list one key, put/get/delete `.carlos-move-probe/<move id>` through the S3 client of `internal/objstore`'s existing probe helper if one exists, else a minimal AWS SDK client), T7 (`release.MaterializeHeld(ctx, s, optDir, rt, version)` with `version` the source report's `Release` (T7 fails "the source has not reported its release yet" without it), Task 7b; on a hardened box it returns `ErrStageBlocked`, and then the pass writes `<DataDir>/moves/held-stage/<host>.json` and touches the `stage-requested` marker through `stageRequester(dd)` (`agent.go:1330`, the existing relay to the root `carlos-stage.service`, whose `carlos adopt --stage-only` now calls `release.ServeHeldStageRequests`); T7 passes only once `release.LiveVersion(optDir, rt.Host)` equals the pinned version, and until then fails "waiting for the root stage pass"; the report records the version; round-4 finding 6); T8 and T9 bind to the named target: this box's id must equal `op.intent.target` (`selectMoveBoxes`'s choice, Task 4), else T9 fails "this box is not the move's target"; the report writer is the named target only. S2 (`ExecBackend.NextSpawnStrict(host)`, Task 7b); S1 wakes a hibernating source and reads the answer from its own process, never from the response cache (round-4 finding 11: `edge.go:1651-1663` serves a cached GET before the activator runs, so a cached 200 could certify a source that cannot wake): `(*edge.Edge).ServeUncached(w, r)` (Task 14 adds it: `ServeHTTP` with the request marked `uncachedProbe` in its context, the same marker pattern as `doorCallerFrom`, which makes `cacheable` false at `edge.go:1651` so neither `GetFor` nor `maybeStore` runs, while the hibernating branch still wakes through `e.act.ServeHTTP`) with `GET /<ready path>`, `Host: <host>`, a recording `ResponseWriter` and a 30 s timeout; `moveCfg.ReadyProbe` is set by `setMovesReadyProbe(e)` from `edge.RunWithActivatorReady`'s callback (`agent.go:613`, where the agent receives its `*edge.Edge`) and fails "edge not ready" before that. Direct socket dialing is not used: it cannot wake a sleeping instance. Writes `TargetReportKey` with `Inputs`, `AttemptsAdmitted` and the measurements. The host-side pass and its test are **written in Task 14** (they need its harness; D12); this task's deliverable is the pure package and `moves.PutReplace`.

Tests (pure) `internal/moves/readiness_test.go`: `TestReadyNeedsFreshReports` below, and `TestReadyRejectsMismatchedInputs` (two fresh passing reports whose `target.Inputs.FilesPlain` and `source.FilesPlain` differ → not ready, the reason naming both digests; the same for `Inputs.EnvReport` against `source.Env.Digest`; equal inputs → ready):

```go
func TestReadyNeedsFreshReports(t *testing.T) {
	now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	pass := func(at time.Time) *TargetReport {
		r := &TargetReport{V: 1, At: at, Checks: map[string]Check{}, AttemptsAdmitted: 1}
		for _, id := range AllChecks {
			r.Checks[id] = Check{OK: true}
		}
		return r
	}
	src := &SourceReport{V: 1, At: now, S1: Check{OK: true}, S2: Check{OK: true}}
	if ok, why := Ready(1<<20, 16<<20, pass(now.Add(-time.Minute)), src, now); !ok {
		t.Fatal(why)
	}
	// Review Focus 5: a passing report older than 10 minutes does not promote.
	if ok, why := Ready(1<<20, 16<<20, pass(now.Add(-11*time.Minute)), src, now); ok || !strings.Contains(why, "stale") {
		t.Fatalf("stale report promoted: %v %s", ok, why)
	}
	// Over the bar, a failed check, a failed S1, a missing report, zero attempts.
	if ok, _ := Ready(17<<20, 16<<20, pass(now), src, now); ok {
		t.Fatal("over the bar")
	}
	bad := pass(now)
	bad.Checks[CheckBudget] = Check{Reason: "needs 131 s, window 120 s"}
	if ok, why := Ready(0, 16<<20, bad, src, now); ok || !strings.Contains(why, "T11") {
		t.Fatalf("failed check: %v %s", ok, why)
	}
	if ok, _ := Ready(0, 16<<20, pass(now), &SourceReport{V: 1, At: now, S1: Check{Reason: "503"}, S2: Check{OK: true}}, now); ok {
		t.Fatal("failed S1")
	}
	if ok, _ := Ready(0, 16<<20, nil, src, now); ok {
		t.Fatal("no report")
	}
	none := pass(now)
	none.AttemptsAdmitted = 0
	if ok, _ := Ready(0, 16<<20, none, src, now); ok {
		t.Fatal("zero attempts admitted")
	}
}
```

Implementation:

```go
package moves

import (
	"fmt"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

const (
	CheckProtocol = "T1"
	CheckSecrets  = "T2"
	CheckEnv      = "T3"
	CheckStorage  = "T4"
	CheckArchive  = "T5"
	CheckDisk     = "T6"
	CheckRelease  = "T7"
	CheckOneOwner = "T8"
	CheckClaim    = "T9"
	CheckLane     = "T10"
	CheckBudget   = "T11"
	CheckQuiet    = "T12"
)

var AllChecks = []string{CheckProtocol, CheckSecrets, CheckEnv, CheckStorage, CheckArchive, CheckDisk, CheckRelease, CheckOneOwner, CheckClaim, CheckLane, CheckBudget, CheckQuiet}

// ReportFreshness bounds how old a report may be and still decide ready
// (§7.3); the cut re-checks it at `admitted` (§7.4).
const ReportFreshness = 10 * time.Minute

// Check is Task 1's (check.go).

type TargetReport struct {
	V                int                  `json:"v"`
	Box              string               `json:"box"`
	Region           string               `json:"region"`
	MoveID           string               `json:"move_id"`
	At               time.Time            `json:"at"`
	Checks           map[string]Check     `json:"checks"`
	Inputs           provision.MoveInputs `json:"inputs"`
	AttemptsAdmitted int                  `json:"attempts_admitted"`
	CutBudgetS       int                  `json:"cut_budget_s"`
	Rates            Rates                `json:"rates"`
}

type SourceReport struct {
	V          int       `json:"v"`
	Box        string    `json:"box"`
	MoveID     string    `json:"move_id"`
	At         time.Time `json:"at"`
	Env        EnvReport `json:"env"`
	S1         Check     `json:"s1"`
	S2         Check     `json:"s2"`
	FilesPlain string    `json:"files_plain"`
	Release    string    `json:"release"`
	Archive    *ArchiveRef `json:"archive,omitempty"`
}

// ArchiveRef names the archive the source published, by exact version.
type ArchiveRef struct {
	ManifestKey     string `json:"manifest_key"`
	ManifestVersion string `json:"manifest_version"`
	SealedKey       string `json:"sealed_key"`
	SealedVersion   string `json:"sealed_version"`
	Plain           string `json:"plain"`
}
```

```go
// Passing reports whether every check passed, naming the first that did
// not in id order.
func (r TargetReport) Passing() (bool, string) {
	for _, id := range AllChecks {
		c, ok := r.Checks[id]
		if !ok {
			return false, id + " not reported"
		}
		if !c.OK {
			return false, id + ": " + c.Reason
		}
	}
	return true, ""
}

// Ready is §7.3's promotion rule: a round at most the bar, a passing target
// report and source readiness, each under ReportFreshness old, and at
// least one probe attempt admitted by the budget (R3-7).
func Ready(roundDelta, bar int64, target *TargetReport, source *SourceReport, now time.Time) (bool, string) {
	if roundDelta > bar {
		return false, fmt.Sprintf("last round moved %d bytes, bar %d", roundDelta, bar)
	}
	if target == nil {
		return false, "no target report yet"
	}
	if now.Sub(target.At) > ReportFreshness {
		return false, "target report is stale"
	}
	if ok, why := target.Passing(); !ok {
		return false, why
	}
	if target.AttemptsAdmitted < 1 {
		return false, "T11: the budget admits no probe attempt"
	}
	if source == nil {
		return false, "no source report yet"
	}
	if now.Sub(source.At) > ReportFreshness {
		return false, "source report is stale"
	}
	if !source.S1.OK {
		return false, "S1: " + source.S1.Reason
	}
	if !source.S2.OK {
		return false, "S2: " + source.S2.Reason
	}
	// The target's checks must have been made against what the source
	// publishes NOW (round-5 finding 9): a fresh passing report for
	// archive A must not promote after the source has published archive B.
	if target.Inputs.FilesPlain != source.FilesPlain {
		return false, fmt.Sprintf("target checked files %s, the source now publishes %s", target.Inputs.FilesPlain, source.FilesPlain)
	}
	if target.Inputs.EnvReport != source.Env.Digest {
		return false, "target checked another launch environment than the source now reports"
	}
	return true, ""
}
```

Host side (`movesreport.go`): the two passes with the checks above, each check in its own small function returning `moves.Check`, the report written with `moves.PutReplace(ctx, s, moves.TargetReportKey(prefix), body)` (a report refreshes every pass; `Put(..., "")` would refuse the second write). Each stubbed hook (`ComposeHeldEnv`, `ProbeStore`, `DiskFree`, `ReleaseReady`, `LaneProbe`) gets one failing case in `TestTargetReportPassFlagsEachCheck`: the hook returns an error and that check alone fails with the hook's reason. The test `TestTargetReportPassFlagsEachCheck` in `movesreport_test.go` builds the harness of Task 14 (`newMoveHarness`) with a target-side configuration (`cfg.Region = "uk"`, `cfg.Box = "uk-box"`), stages a `move.json`, a serving-then-moving claim with `touched` lacking `uk`, no archive, and asserts the written report has `T9` failing with "touched", `T5` failing with "no archive", `T1` passing, and that after `hostclaim.Touch` and an archive are added the two pass on the next pass. T3, T4, T6, T7, T10 take injectable hooks on `moveCfg` (`ComposeHeldEnv`, `ProbeStore`, `DiskFree`, `ReleaseReady`, `LaneProbe`) that the test stubs to pass.

- [ ] **Step 2: Run tests to verify they fail**, **Step 3: implement**, **Step 4: run** as above.

Run: `nice -n 10 go test ./internal/moves ./internal/host -run 'TestReadyNeedsFreshReports|TestTargetReportPass' -count=1 -p 1`
Expected: PASS after implementation.

T4 against a real store (§14.1): add `TestT4StorageProbeMinio` in `internal/host/movesreport_minio_test.go`, gated on `CARLOS_MINIO_TEST=1` and the `MINIO_*` variables the way `TestDeliveredContractMinio` is, creating a bucket with the test's credentials and asserting the probe lists, puts, gets and deletes `.carlos-move-probe/<move id>` and reports `T4` failing with the store's error when the credentials are wrong. `.amadan/ci.d/30-minio-contract` runs only `go test ./internal/objstore/ -run TestDeliveredContractMinio` (line 330); add a second invocation `go test ./internal/host/ -run TestT4StorageProbeMinio -count=1 -v` under the same environment and assert its `PASS` line the way the step asserts the first, so the test runs in CI rather than only skipping.

- [ ] **Step 5: Commit**

```bash
git add internal/moves/readiness.go internal/moves/readiness_test.go
git commit -m "moves: readiness reports T1 to T12, S1, S2 and the promotion rule (§7.3)

Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>"
```

---

### Task 12: The `hold_op` column (built before Task 13, which reads it)

**Files:**
- Modify: `internal/registry/registry.go` (`Route.HoldOp`, migration, `routeCols`, `scanRoute`, `Upsert` placeholders and `DO UPDATE` set, `SetHold`, `ReleaseHold`)
- Test: `internal/registry/hold_test.go`

**Interfaces:**
- Produces: `Route.HoldOp string`; `(r *Registry) SetHold(host, status, op string) error` (status one of `moving`, `landing`, `restoring`, `releasing`; refuses others); `(r *Registry) ReleaseHold(host, op string) (bool, error)` (`UPDATE routes SET status='ready', hold_op='' WHERE host=? AND hold_op=?`, true when a row changed); `(r *Registry) HoldRows() ([]Route, error)` (every row with `hold_op != ''`; Task 13's rollback hold rule and Task 7b's `heldStageAuthority` read it); `(r *Registry) DeleteIfHold(host, op string) (bool, error)` (`DELETE FROM routes WHERE host=? AND hold_op=?`; the source's row deletion at finalization, §7.9 step 3; here rather than Plan 3 so Plan 3 Task 8 does not depend on Task 7, D12; its negative test: a row held by another op, or not held, is not deleted and returns false); `registry.HoldStatuses = map[string]bool{...}`; `registry.IsHold(status string) bool`.

- [ ] **Step 1: Write the failing test**

```go
package registry

func TestHoldIsConditional(t *testing.T) {
	r := openTestRegistry(t) // the file's existing helper that opens a temp registry
	if err := r.Upsert(Route{Host: "h", Kind: "instance", Socket: "/s", App: "a", Hibernate: true}); err != nil {
		t.Fatal(err)
	}
	if err := r.SetHold("h", "moving", "mv_abcdefghijklmnopqrstuvwxyz"); err != nil {
		t.Fatal(err)
	}
	rt, _ := r.Get("h")
	if rt.Status != "moving" || rt.HoldOp != "mv_abcdefghijklmnopqrstuvwxyz" || !IsHold(rt.Status) {
		t.Fatalf("held row: %+v", rt)
	}
	if err := r.SetHold("h", "ready", "x"); err == nil {
		t.Fatal("ready is not a hold")
	}
	// §5.2: a late write from a finished operation matches nothing.
	if changed, err := r.ReleaseHold("h", "mv_other0000000000000000000000"); err != nil || changed {
		t.Fatalf("release under another op: %v %v", changed, err)
	}
	if changed, err := r.ReleaseHold("h", "mv_abcdefghijklmnopqrstuvwxyz"); err != nil || !changed {
		t.Fatalf("release: %v %v", changed, err)
	}
	rt, _ = r.Get("h")
	if rt.Status != "ready" || rt.HoldOp != "" {
		t.Fatalf("after release: %+v", rt)
	}
	// Upsert preserves hold_op through routeCols.
	r.SetHold("h", "landing", "mv_abcdefghijklmnopqrstuvwxyz")
	rt, _ = r.Get("h")
	if err := r.Upsert(*rt); err != nil {
		t.Fatal(err)
	}
	rt, _ = r.Get("h")
	if rt.HoldOp == "" {
		t.Fatal("Upsert dropped hold_op")
	}
}
```

- [ ] **Step 2: Run to verify it fails**, **Step 3: implement**: add `` `ALTER TABLE routes ADD COLUMN hold_op TEXT NOT NULL DEFAULT ''` `` to the migration list; `hold_op` appended to `routeCols`; `&t.HoldOp` appended to `scanRoute`; one more `?` in `Upsert` and `hold_op=excluded.hold_op` in its `DO UPDATE`; the field `HoldOp string // the operation holding Status (moves spec §5.2); "" when not held` after `Status`;

```go
// HoldStatuses are the row statuses the edge never serves, ticks refuse and
// no ordinary wake reaches (moves spec §5.2).
var HoldStatuses = map[string]bool{"moving": true, "landing": true, "restoring": true, "releasing": true}

func IsHold(status string) bool { return HoldStatuses[status] }

// SetHold writes a hold status with the operation holding it.
func (r *Registry) SetHold(host, status, op string) error {
	if !IsHold(status) || op == "" {
		return fmt.Errorf("registry: %q with op %q is not a hold", status, op)
	}
	res, err := r.sql.Exec(`UPDATE routes SET status = ?, hold_op = ? WHERE host = ?`, status, op, host)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("no route for host %q", host)
	}
	return nil
}

// ReleaseHold is §5.2's one conditional statement: a row leaves a hold only
// under the op that holds it. false means nothing matched.
func (r *Registry) ReleaseHold(host, op string) (bool, error) {
	res, err := r.sql.Exec(`UPDATE routes SET status = 'ready', hold_op = '' WHERE host = ? AND hold_op = ?`, host, op)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
```

Check `Fingerprint`/`SnapshotFingerprint` (`registry.go:2170`, `:2366`): if they enumerate columns by name, add `hold_op`; if they use `routeCols`, nothing to do.

- [ ] **Step 4: Run**: `nice -n 10 go test ./internal/registry ./internal/provision ./internal/edge -count=1 -p 1` → PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/registry
git commit -m "registry: hold_op, SetHold and the conditional ReleaseHold (moves §5.2)

Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>"
```

---

### Task 13: The protocol floor and `moves_protocol` (after Task 12: it reads `hold_op`)

**Files:**
- Create: `internal/host/movesfloor.go`, `internal/host/movesfloor_test.go`
- Modify: `internal/host/edgesfile.go` (fields and writer), `internal/host/edgesfile_test.go`, `internal/host/systemapply.go` (`armFloor`, `activationAllowed`, the `decidePrev` sidecar and verdict), `internal/host/systemapply_test.go`, `internal/console/server.go` (publish the console's fingerprint and protocol at startup, switch on only), `internal/host/units/carlos-system-recover.service` and `internal/host/units/carlos-system-update.service` (the `.prev` selection by the floor, `prev_ok`), `internal/host/host_test.go` (the unit assertions and the shell-level selection test), `internal/host/movesfloor.go` and `internal/host/movesfloor_test.go` (the agent's hourly refresh of the local floor files and the edges-file fields' readers)

**Interfaces:**
- Produces: `moves.ConsoleKey = "control/moves-console.json"`, `moves.ConsoleRecord{V int; Protocol int; SecretsKeyFP string; At time.Time}`; `moves.FloorFile = ".moves/floor.json"` and `moves.FloorMinReleaseFile = ".moves/floor.min-release"` (relative to `DataDir`); `moves.PrevVersionFile = "carlos.prev.version"` and `moves.PrevAllowedFile = "carlos.prev.allowed"` (beside `.prev` under `optDir`). `moves.ProtocolVersion`, `FloorKey`, `Floor`, `ReadFloor` and `ReleaseAtOrAbove` **are Task 1's** (`floor.go`; Task 4 reads them).
- `edgesFile.MovesProtocol int \`json:"moves_protocol"\`` (not omitempty: absent means a box below any floor); `edgesFile.MovesFloorMinRelease string \`json:"moves_floor_min_release,omitempty"\`` (the local floor file's `min_release`; absent means the box has not armed a floor); `edgesFile.PrevRelease string \`json:"prev_release,omitempty"\`` (`carlos.prev.version`'s content; `"none"` when there is no `.prev`; absent means unknown); `edgesFile.PrevAllowedFor string \`json:"prev_allowed_for,omitempty"\`` (`carlos.prev.allowed`'s content, the floor `.prev` was judged at or above; absent when there is no verdict, which the door treats as below the floor).
- **The floor is enforced at executable selection, by the units themselves, and by the applier** (§11, "every path that activates an executable"; round-5 findings 3 and 4; round-6 findings 4 and 5). Durable files, all written synchronously by root, never deleted once written except where said: (1) `<DataDir>/.moves/floor.json` and the one-line `<DataDir>/.moves/floor.min-release`, written by `carlos system apply` from `control/moves-protocol.json` **before it stages anything** (`install`'s first step, after `openSystemStore`; temp file, fsync, rename) and refreshed by the agent's hourly edges-file loop (the agent may write `/data`, `carlos-edge.service:37`; `<optDir>` it may not, round-4 finding 6); (2) `<optDir>/carlos.prev.version`, written by `decidePrev` (`systemapply.go:506-522`, which already runs `.prev version` to learn it) with that version, durably, **before the update journal is written**; (3) the **verdict file** `<optDir>/carlos.prev.allowed`, whose content is the floor `min_release` that `.prev` was judged against: written when `moves.ReleaseAtOrAbove(prevVersion, floor.MinRelease)` holds **and** the registry holds no `hold_op` row (§11, "any downgrade of a participant in a held operation is refused": a `.prev` is a downgrade by definition), removed otherwise. The judge is `host.judgePrev(optDir, dataDir, reg)`: run by `decidePrev` at every apply (before the journal) and by every root `carlos adopt` pass (the hourly timer and `carlos-stage.service`), so a raised floor or a new hold is re-judged within the hour, or within seconds when the agent touches the `stage-requested` marker, which every `SetHold` caller does (Task 12's rule). The units then select the executable by **file equality alone**: both `ExecStart` lines become `/bin/sh -c 'if [ -f /opt/carlos/system/router/journal.json ] && [ -x /opt/carlos/carlos.prev ] && { ! [ -s /data/.moves/floor.min-release ] || cmp -s /data/.moves/floor.min-release /opt/carlos/carlos.prev.allowed; }; then exec /opt/carlos/carlos.prev system apply --recover; fi; exec /opt/carlos/carlos system apply --recover'` (`system apply` without `--recover` in the update unit). The line contains **no `%` and no `$`**: systemd expands `%` specifiers and `$VAR` references in `ExecStart` before the shell sees them (`systemd.unit(5)`, `systemd.service(5)`), which is what sank rev 6's `printf "%s\n%s\n" ... | sort -V` form (round-6 finding 4), and `sort -V` would also have ordered `v0.30.0-rc.1` above `v0.30.0`, unlike `ReleaseAtOrAbove`; the version comparison now happens once, in Go, when the verdict is written, and the shell only compares the verdict's floor with the current floor (`cmp`, diffutils, on every Debian box). No floor file → `.prev` as today. A floor file and no verdict, or a verdict for an older floor → the current `carlos system apply` runs, and its `activationAllowed` refuses a bad activation itself (below). `host_test.go:1314-1330`'s unit assertions gain `floor.min-release`, `carlos.prev.allowed` and `cmp -s` for both units (red before the unit edit).

  **The applier's own rule**, `(a *systemApplier) activationAllowed(version string) error`, covers every activating path with both halves of §11 (round-6 finding 5): below `Floor.MinRelease` (reading **only** `<DataDir>/.moves/floor.json`; boot recovery runs before networking, `systemapply.go:109`) is refused, and when `reg.HoldRows()` (Task 12) is non-empty, any `version` below the running release (`systemBinaryPath` `version`, the same `ops.run` `decidePrev` uses) is refused with "a participant in a held operation does not downgrade": called in `install` for `req.Version` (after `armFloor`), in `rollback` and in `restoreFiles` (which `recoverIfNeeded` calls directly, bypassing `rollback`) for the version `carlos.prev.version` records (a `.prev` without a sidecar is below any armed floor).

  **The admission-to-enforcement boundary** (round-5 finding 3): the console admits a move only when every edges file of both regions publishes `moves_floor_min_release` equal to the published floor's `min_release` (the box has written its local floor files, so its units already select by them) and either `prev_release == "none"` or `prev_allowed_for` equal to that same `min_release` (the box's `.prev` has been judged at or above the floor, by the same `ReleaseAtOrAbove` the console would use; Task 4's `FloorOK`). So at the moment a move is committed, every participant's recovery already selects by the floor and its `.prev` is already judged; nothing asynchronous has to happen on a box after admission, and a crash right after the commit recovers correctly. A floor raised later invalidates every verdict at once (the floor file changes, the verdict names the old floor) until root re-judges, and the door refuses new moves until every box's file shows the new value.

  **Dormancy (D13; round-5 finding 4):** the floor is the one Phase 1 element not behind the switch, by design: it is a safety property armed by an operator action (publishing `control/moves-protocol.json`, create-only, before the first production move, §11), not by the switch. A deployment that never published the object has no floor files anywhere, `prev_ok` is true, `activationAllowed` finds no local file and proceeds with one log line, and the registry is not consulted: `main` behaves exactly as today. Once armed, the floor stays armed if the switch is later turned off. `activationAllowed`'s downgrade half consults the registry only when a floor is armed; no `hold_op` row exists in a deployment where the switch was never on. The agent writes no marker and no `participants.json`: rev 5's `hold-prev` marker is withdrawn (its asynchronous publication left exactly the window the review named).

- [ ] **Step 1: Write the failing tests**

(`TestFloorReadAndCompare` and `floor.go` are Task 1's.) In `internal/host/systemapply_test.go`, beside the existing applier tests: `TestSystemApplyArmsTheFloorBeforeStaging` (the store holds `min_release: "v0.30.0"`; `install` of a pointer at `v0.29.0` writes both local floor files first, then refuses with "moves protocol floor" and leaves the binary untouched); `TestBootRecoveryUsesTheArmedFloorOffline` (the store errors on every read; the local floor names `v0.30.0`; `carlos.prev.version` says `v0.29.0` → `restoreFiles` refuses; `v0.30.0` → proceeds; no sidecar → refuses); `TestDecidePrevWritesTheSidecarAndVerdictBeforeTheJournal` (the fake `ops.run` answers `version`; the sidecar and the verdict exist before `journal.json` appears; the verdict names the floor; with `.prev` below the floor, or a `hold_op` row present, no verdict is written and an old one is removed); `TestHeldParticipantRefusesEveryDowngrade` (round-6 finding 5: floor `v0.30.0`, running `v0.32.0`, a `hold_op` row: `install` of `v0.31.0`, `rollback` and `restoreFiles` to a `.prev` at `v0.31.0` all refuse; without the row all three proceed); `TestFloorIsDormantWithoutTheObject` (no object and no local files, a registry with a held row: `install`, `rollback` and `restoreFiles` all proceed; then an armed local file and the switch off: a below-floor `restoreFiles` still refuses). In `host_test.go`: `TestSystemUnitsSelectPrevByTheFloor` (round-6 finding 4: first asserts both `ExecStart` lines contain neither `%` nor `$`, the two expansions systemd applies before the shell runs, then extracts the `sh -c` body from the unit text and runs it with `/opt/carlos` and `/data` rewritten to a temp root and stub `carlos`/`carlos.prev` scripts that record which ran: no floor file → `.prev`; floor `v0.30.0` and a verdict naming `v0.30.0` → `.prev`; a verdict naming `v0.29.0` → current; floor present and no verdict → current). In `edgesfile_test.go`: `TestEdgesFilePublishesMovesProtocolFloorAndPrev` (`"moves_protocol":1`; `moves_floor_min_release` from the local file, absent without it; `prev_release` from the sidecar, `"none"` without a `.prev`; `prev_allowed_for` from the verdict, absent without one). The door (Task 4) reads the live snapshot and `complete()` (every edges file and every status snapshot read; the floor question needs every file, and liveness is already required for eligibility).

- [ ] **Step 2: Run tests to verify they fail**, **Step 3: implement**:

`internal/moves`: `ConsoleKey`, `ConsoleRecord` and the three file-name constants only (`floor.go` is Task 1's). Edges file: add the four fields in the writer at `edgesfile.go:722-736` (`MovesProtocol: moves.ProtocolVersion`; `MovesFloorMinRelease` read from `<DataDir>/.moves/floor.min-release`, `PrevRelease` from `<optDir>/carlos.prev.version` or `"none"` when `.prev` is absent, `PrevAllowedFor` from `<optDir>/carlos.prev.allowed`; all read at each write); the console's `edgesFilePlacementView` already carries the same fields (Task 4). Units: the two `ExecStart` lines above. Console startup, **only when `s.cfg.MovesEnabled`** (D13: off publishes nothing; `TestConsoleRecordNeedsTheSwitch`), where the edges-dependent config is logged (`server.go`): `moves.PutReplace(ctx, s.cfg.Releases, moves.ConsoleKey, json(ConsoleRecord{V:1, Protocol: moves.ProtocolVersion, SecretsKeyFP: fp, At: now}))` with `fp, _ := appconfig.PublicFingerprint(s.cfg.SecretsPub)` (empty when unset), best-effort, logged on failure; a second console start replaces the record (a create-only `Put` would fail every restart after the first). `systemapply.go`: `(a *systemApplier) armFloor(ctx) error` (first in `install`: `moves.ReadFloor` from `a.store`, the store `openSystemStore` returned, stored on the applier (add the field if absent); when present, both local files written durably; a store error with a local file present keeps the local file; absent everywhere → no floor) and `(a *systemApplier) activationAllowed(version string) error` as described above (the floor half from the local file alone, `fmt.Errorf("moves protocol floor: %s is below %s", version, f.MinRelease)`; the downgrade half from `reg.HoldRows()` and the running version); a refusal in `restoreFiles` leaves the journal and returns the error (the box stays on the failed build, paged by the existing result path), per §11. `decidePrev` writes the sidecar durably with the version it already obtains from `.prev version`, then runs `judgePrev`, before the journal. `movesfloor.go`: `judgePrev(optDir, dataDir string, reg *registry.Registry) error` and the agent's hourly floor refresh; `carlos adopt` (every mode, root) calls `judgePrev` after its pass.

- [ ] **Step 4: Run**: `nice -n 10 go test ./internal/moves ./internal/host ./internal/console -count=1 -p 1` → PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/moves internal/host internal/console
git commit -m "moves: the protocol floor armed on disk and enforced at executable selection; edges file publishes moves_protocol, the armed floor and prev_release (§11)

Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>"
```

---

### Task 14: Preparing and ready rounds on the new layout

**Files:**
- Modify: `internal/host/movespass.go` (`moveCfg`, `armMovesPass`, `runMoveRound`'s `MovePreparing`/`MoveReady` arm, `MoveAborting` arm's prefix), `internal/host/movespass_test.go` (`fakeMoveMirror` gains `CopyVersioned`/`PutVersioned`; `moveHarness` gains a `lease.VersionedStore` fake and a staging-lease fake), `internal/host/agent.go` (`setMovesReadyProbe` in the `RunWithActivatorReady` callback), `internal/host/movesreport.go`, `internal/host/movesreport_test.go`, `internal/host/movesreport_minio_test.go` and `.amadan/ci.d/30-minio-contract` (Task 11's host side, built here), `internal/lease/mirror.go` (`MirrorPrefixKeep`), `internal/edge/edge.go` (`ServeUncached` and the `uncachedProbe` context marker beside `doorCallerFrom`), `internal/edge/edge_test.go` (`TestServeUncachedBypassesTheCacheAndWakes`: the cache primed with a 200 for the path and a fake activator whose wake fails: `ServeHTTP` answers the cached 200, `ServeUncached` answers the wake failure and stores nothing)

**Interfaces:**
- `moveCfg` gains: `Box string` (the box label `metricsBoxLabel` gives), `DeployBucket, DeployBucketRegion string` (from `CARLOS_DEPLOYMENT_BUCKET` and `CARLOS_AWS_REGION`/the IMDS region the edges loop resolves; **empty means Phase 1 rounds refuse** (round-5 finding 11: a 15-minute `lease.Acquire` can never satisfy the signing guard, and a per-participant bucket is not one shared coordination location): the round writes S1 "this deployment has no deployment bucket for the staging lease" and does nothing else; the harness supplies a staging-lease fake, so tests never need the bucket), `Versioned func(ctx, bucket, region string) (lease.VersionedStore, error)`, `StagingLease func(ctx, targetRegion, host string) (moves.SafeUntilGuard, func(context.Context) error, error)`, `SecretsKey string` (`CARLOS_SECRETS_KEY`), `SecretsPub *ecdh.PublicKey`, `LaunchEnv func(host string) (env map[string]string, shadowed []string, err error)`, `Timers func(host string) ([]registry.Timer, error)`, `FilesDir func(host string) (dir, envPath string)` (flat: `<DataDir>/<host>/`, `<DataDir>/<host>.env`), `ReadyProbe func(ctx, host string) moves.Check` (S1 through `(*edge.Edge).ServeUncached`, Task 11's definition; set by `setMovesReadyProbe(e *edge.Edge)` from `RunWithActivatorReady`'s callback, `agent.go:613`; "edge not ready" before that), `StrictNext func(host string) moves.Check` (S2: `ExecBackend.NextSpawnStrict`, Task 7b).
- The switch (Task 0, D13): `moveCfg.Enabled` decides which worker runs. **Off:** today's `runMoveRound` (renamed `legacyMoveRound`, unchanged, with its tests unchanged) handles every record exactly as main does; an id'd record (none exists while the switch was never on) is skipped with one log line a minute. **On:** `phase1MoveRound` below handles id'd records; a legacy record is refused with one log line a minute (M-C: MV-N7's sentence in the log, not to a user).
- The interim abort (until Plan 5 Task 1 replaces it): for `aborting`, the source deletes its own `move-snapshots/<host>/<id>/` and receipts, then `hostclaim.Update(ReleaseMove(id, cfg.Box))` (Task 3), then `MoveGuardedAbortComplete(g, now)`; **the crash boundary between those two writes** (round-5 finding 10): a round that finds the record `aborting` and the claim already `serving` completes the record only when `hostclaim.RequireReleasedMove(id)` holds (the serving op's journal names this move as the one it released, Task 3); a serving claim without that evidence was released by someone else (the console pass, Plan 5) and the round leaves the record to it with one log line; `TestInterimAbortReleasesTheClaim` adds the crash case (stop the round after the claim release; run it again; the record completes; and a serving claim with no evidence does not complete it); the staging lane in the target bucket is left for Plan 5's target-owned park (the source deletes nothing there: M17 allows it, INV-8 does not want it).
- **Every transition is guarded by op identity** (Task 2's `MoveGuard{ID: rec.Move.ID, Incarnation: rec.Move.Incarnation}`, captured when the round read the record): `MoveGuardedPromoteReady`, `MoveGuardedCut`, `MoveGuardedAbortComplete`; a replacement move between the read and the CAS is `ErrMoveConflict` and the round ends (`TestRoundNeverAdvancesAReplacementMove`).
- **The source copy is bound to the claim's location and generation** (round-3 finding 5), never to `HibernatePrefix(cfg.OwnPrefix, host)`: `moves.ReplicaSource(h hostclaim.Holder) (prefix string, keep func(rel string) bool)`: `base := strings.TrimSuffix(h.Location, "/") + "/"` first (`Claim.Validate` accepts only a location WITHOUT a trailing slash, `claim.go:245`, and `genselect.requestLocation` adds the separator the same way, `select.go:160-166`; a naive join would yield `instances/h/<inc>g-cur/` and an empty listing, round-4 finding 4); for generation `""` or `hostclaim.RootGeneration`, `prefix = base` and `keep` admits only `<level 0000-0009>/<min>-<max>.ltx` directly under it (not `g-*/`, not a 64-hex child incarnation, not `generation.json`, `lock.json` or `closed/`); for a generation `g`, `prefix = base + "g-" + g + "/"` and `keep` admits its level directories. `lease.MirrorPrefix` gains a variant `lease.MirrorPrefixKeep(ctx, m, srcBucket, srcPrefix, dstBucket, dstPrefix, rc, keep func(rel string) bool)` (`MirrorPrefix` is `MirrorPrefixKeep` with `keep == nil`), so the lane holds the generation's LTX files flat under `replica/<level>/…` and nothing else. `TestReplicaSourceSelectsTheClaimsGeneration`: the holder comes from a claim written through `hostclaim.Update` (so its location is the validated `instances/<host>/<inc>` form, no trailing slash) and the asserted prefix is `instances/<host>/<inc>/g-cur/`; a location with two incarnations, a `g-old/` generation and the live `g-cur/`: only `g-cur/`'s level files are copied; a legacy root location (`instances/<host>`) with `g-x/` beside its level directories copies the level directories only.
- The round, per in-flight record this box owns, in order (§7.3, K5, K12), **after** taking the staging lease (`lease.AcquireTTL(..., moves.StagingLeaseTTL)`) and **then** re-reading the claim under it (§7.3: every round takes the lease first, then revalidates the claim's op id and phase): refuse a legacy record (log once a minute, `return nil`); refuse a nested row (`rt.DBPath != provision.DefaultDBPath(dataDir, host)`: "nested instances cannot move yet"); refuse a source with `<DataDir>/<host>-sidecar.env` present or any refused registry column set on its row (`Caps`, `Unit`, `Backing`, `Platform`, `Tunnel`, `FleetBox`, `Pool`, `Canary`, `Addr`, `Addrs`, `Health`, `Replica`, `Replicas`; §6.2, §7.1), writing the reason into the source report's `S1` so the operator sees it in `carlos move status`; refuse likewise (S1, M-C17's sentence) a source whose store binding exists: `objstore.GetIn(ctx, s, acct, app, provision.InstanceStoreEnv(rec))` non-nil, the door's check (Task 4) repeated every round before the first staging write, a read error ending the round; `hostclaim.RequireMoveOp(id, KindMoving, "")` on the claim read under the lease and holder incarnation = `rec.Move.Incarnation`; if the target region or the target box (`Op.Intent["target"]`) is not in `Touched`, `hostclaim.Update(... Touch(id, []string{to}, []string{targetBox}))` (K12 and T9 both hold from the first staging write; the target's `checking` re-adds its box idempotently); `move.json`: `stagingMirror.PutIfAbsentVersioned(move.json)` through the guarded staging mirror (Task 6; **every** write into the target bucket, `move.json`, `replica/`, `files/`, `timers/` and Task 11's `probe/` measurement object, goes through the one guarded path: `guardedMirror` implements `lease.MirrorStore`, `VersionedCopier` and `VersionedPutter` over `*lease.StagingMirror` by calling `Guarded.Before` and passing its `signAt` to `CopyVersionedAt`, `PutVersionedAt`, `PutIfAbsentVersionedAt` and `DeleteAt`, Task 6; nothing calls `lease.VersionedStore` against the target bucket); success records the returned version in the ledger; `lease.ErrExists` records `move_json: "present"` and the round goes on. The source cannot tell its own lost-response PUT from a foreign object (M17 forbids the read, and a ledger intent written first cannot tell them apart either: round-2 finding 7), so **the target owns that validation**: T9 reads `moves/<host>/<id>/move.json` in its own bucket and requires `move_id == rec.Move.ID`, `incarnation == holder.incarnation`, `host`, `from`, `to` all equal to the record's; a mismatch fails T9 with "the staging lane holds another move's move.json" and the move never becomes ready (the operator aborts; the target's park retires the lane); `checking` repeats the same check before any local write. The id is 128 random bits, so the case is a replayed request or a bug, never a collision in practice; `MirrorPrefixKeep(ReplicaSource(holder) → ReplicaPrefix, keep)` through the guarded staging mirror, whose caller retries a failed call only by calling again (a new check, a new signature); compute `archive.PlainDigest`; when it differs from the receipts' recorded plain, `archive.Build` + `archive.Seal` to a temp file, `PutVersioned` to `FilesPrefix+"files-<sealed>.sealed"` and `.json` (manifest), record both keys and both returned versions in the ledger's `archive_versions` and publish them as the source report's `Archive`; write the source report with `LaunchEnv` → `moves.ReportEnv`, S1 and S2; read the target report; `moves.Ready(round.DeltaBytes(), cfg.ReadyDelta, target, source, now)`; on ready from preparing, `MoveGuardedPromoteReady(g, now)` and `nudgeSerial`; in `ready`, keep mirroring. For `cut == "auto"` and `ready`, the source itself CASes `MoveGuardedCut(g)` (Task 2's signature: the cut stamps nothing at `requested`) (§7.4 "cut door or the source (auto-cut)"); Plan 2 picks it up.
- Receipts: `lease.Receipts{Bucket: cfg.OwnBucket, Key: moves.ReceiptsKey(host, id)}`; a per-op `moveLedger` JSON beside it at `move-receipts/<host>/<id>-moves.json` records `move_json_version`, `archive_plain`, `archive_sealed`, `archive_versions`.

Tests: the legacy tests (`TestMovesPassPrepareAndPromote`, every `TestMovesPassCut…`, `TestMovesPassAbort…`) stay as they are and run with the switch off; the new tests run the harness with `cfg.Enabled = true` and a `MoveStart`ed record: `TestPhase1PrepareAndPromote` (keys under `moves/<host>/<id>/replica/<level>/…`, `move.json` present; the round is not promoted until a passing fresh `target.json` exists in the harness store), `TestPhase1IsInertWithTheSwitchOff` (an id'd record and the switch off: no copy, no CAS, one log line), `TestStagingMoveJSONReplayAfterLostLedger` (Review Focus 2: the fake versioned store answers `ErrExists` and refuses every `GetVersion`/`OpenVersion` of the target lane with an access-denied error; the round proceeds and records `present`; the target-side `TestTargetReportPassFlagsEachCheck` has the matching case: a `move.json` naming another move id fails T9 with the lane sentence), `TestInterimAbortReleasesTheClaim`, `TestRoundNeverAdvancesAReplacementMove`, `TestReplicaSourceSelectsTheClaimsGeneration`, `TestEveryStagingWriteIsGuarded` (a `Guarded` whose `Now` is past the bound: the round issues no request of any class, `move.json`, replica copy, archive, timers or probe object), `TestPreparingRefusesLegacyNestedAndRefusedColumns`, `TestPreparingTouchesTheTargetRegionAndBoxFirst` (the claim's `touched.regions` gains `uk` and `touched.boxes` gains `uk-box` before the fake mirror sees a copy, from a claim that never touched either), `TestStagingWriterRetriesWithANewCheck` (the fake mirror fails one copy; the lane calls `Before` again before the retry; a `Now` past the bound makes the retry `ErrLeaseUnsafe` and the round ends without a second SDK call), `TestSourceReportIsWrittenEachRound` (two rounds, the second's report replaces the first: `PutReplace`), `TestArchiveIsRebuiltOnlyWhenPlainChanges`, `TestAutoCutMarksCuttingFromReady`, `TestPreparingRelaysHeldStageOnAHardenedBox` (round-6 finding 3: from a `MoveStart`ed record with **no** target registry row, the target pass's `materializeHeldStage` seam fails with `EROFS`; the pass writes `moves/held-stage/<host>.json` naming the source report's `Release` and touches the `stage-requested` marker; `release.ServeHeldStageRequests` with `heldStageAuthority` (claim `moving`, target this box, no row, the report's `Release`) materializes into the temp `optDir`; the next pass finds `LiveVersion` equal and T7 passes; a request naming a version the source report does not, or an op the claim does not, is refused and `live/<host>` untouched).

- [ ] **Step 1: Write the failing tests**, **Step 2: run**, **Step 3: implement**, **Step 4: run** `nice -n 10 go test ./internal/host -run 'TestMovesPass|TestStaging|TestPreparing|TestSourceReport|TestArchiveIsRebuilt|TestAutoCut' -count=1`.

- [ ] **Step 5: Commit**

```bash
git add internal/host internal/edge internal/moves internal/lease .amadan/ci.d/30-minio-contract
git commit -m "host: preparing and ready rounds on the per-operation staging layout, under the staging lease (§7.3)

Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>"
```

---

### Task 15: The copy gate

**Files:** modify `approved_copy_test.go`; the record `docs/superpowers/plans/2026-10-06-moves-phase1-copy.md`. The record lives on the design branch `design-moves-any-region`, not on `main` (round-4 finding 14): this task's first step copies it into the implementation branch (`git show <design sha>:docs/superpowers/plans/2026-10-06-moves-phase1-copy.md > docs/superpowers/plans/2026-10-06-moves-phase1-copy.md`, the design sha named in the commit message) and the gate reads that committed copy; a record missing from the tree fails `TestMovesCopyRecordIsComplete`.

The gate exists from this plan on, so every later plan's strings are checked the day they are written (index D12). Two checks, modelled on the existing `TestApprovedCopyIsApplied` (`approved_copy_test.go:87`), which compares the record against a **separately pinned inventory** so a deleted row is caught:

- `movesCopyIDs` is a literal in the test file: `M-C1` to `M-C22` (the record's spec rows as of spec rev 7.21; M-C21 and M-C22 arrived with revs 7.20 and 7.21) and every `MV-N<n>` id the plans introduce (each plan's "Gate and copy" task appends to this literal as it appends rows to the record). `TestMovesCopyRecordIsComplete` fails when the record lacks an id the literal names, or names an id the literal does not.
- `TestMovesApprovedCopyIsApplied`: every `approved` row's text appears byte for byte in the file the row names (as the existing test checks, through string literals for short texts).
- `TestPendingCopyKeepsTheSwitchOff` (D13): while any row of the record is `pending`, `moves.DefaultEnabled` (Task 0's compiled default of `CARLOS_MOVES_PHASE1`) must be `false`, so no pending sentence can reach an operator through a default deployment; the day Paul approves the record, one commit flips the default and this test's condition inverts (every row `approved`). Pending strings may be wired as the tasks are built; the gate is on enablement, not on each call site.
- Negative fixtures under `testdata/moves-copy/`: a record missing an id, a row whose text changed after approval, a record with a pending row beside a `DefaultEnabled = true`; each is loaded by a table test that expects the corresponding failure.

- [ ] Write the tests, run them red (the record has only pending rows; the three negative fixtures fail as expected), implement, run green, commit: `git commit -m "copy gate for the moves series: the pinned inventory, the ship check (§20)" ...`

---

### Task 16: Gate and hand-off

- [ ] Run the full gate serial and niced: `nice -n 10 go build ./... && nice -n 10 go vet ./... && nice -n 10 go test ./... -count=1 -p 1 && gofmt -l . && nice -n 10 make test`; then `GOOS=darwin go build ./... && GOOS=windows go build ./... && GOOS=linux GOARCH=arm64 go build ./...`.
- [ ] Confirm `go build .` on darwin links `internal/moves/archive` (no Linux-only syscalls were added).
- [ ] Every new user-facing string of this plan is in `docs/superpowers/plans/2026-10-06-moves-phase1-copy.md` under "Plan 1" and in `movesCopyIDs`.
- [ ] Commit: `git commit -m "moves plan 1: gate clean" ...` only if the gate changed anything.

## Self-review notes

Spec coverage for this plan: the switch (Task 0, D13), §3 (Task 1), §7.2 (Task 2), K2/K12 (Task 3), §7.1 and §12 door with rev 7.20's one-box refusal and `choose()` (Task 4), §7.3 layout, lease, signing, seal-by-version groundwork (Tasks 5, 6, 14), §8 (Task 7), §9.1, §9.2, §5.3 strict spawns (Task 7b), §9.4 snapshot and digest (Task 8), §7.3 launch report and T3 (Task 9), T11 (Task 10), T1 to T12, S1, S2 and `ready` (Task 11), §5.2 column (Task 12), §10 and §11 (Task 13), the copy gate (Task 15). Not in this plan, by design: the cut (Plan 2), every claim transition after `moving` (Plans 2 to 5), abort's target-owned park (Plan 5; Task 14's interim abort releases the claim and deletes only the source's own snapshots and receipts; the staging lane waits for the target's park). The legacy move path stays reachable while the switch is off and is retired in Plan 6 Task 8.
