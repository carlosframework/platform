# Seeded Instances, Plan 5: `carlos instances create --from` Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A member or an `instance`-role service credential creates a new instance whose database starts as a copy of a sibling's replica, at the latest transaction or a named TXID, inside the same app, account and region, with its own environment and an empty private store.

**Architecture:** The create door (`handleAPIInstanceCreate`) runs every existing check, then hands a request carrying `"from"` to `createFrom` in a new file. It checks the region's readiness (Plan 3), resolves the source with `resolveDBSource` (factored out of `dbGate`, whose own person-only gate and messages stay), plans the restore through `dbdoor.PlanRestore` (the last planned LTX header's `Commit × PageSize` is the restored size), admits it against the 4 GiB limit and a shared scratch reservation pool with per-app and deployment limits, reserves the record (`reserving`, with the seed `ID`), provisions the private store marked with that seed `ID`, restores with `dbdoor.RestoreToTarget` into private scratch under a 30-minute deadline and a size watcher, uploads the file with one `PutFrom`, and publishes the record `ready`. Any failure after the reservation CASes the record to `aborted`. The console restores through its own in-process door (`replicaDoer`), so the restore is the same code `carlos db pull` runs.

**Tech Stack:** Go 1.25, litestream v0.5.14 (`CalcRestorePlan`, `RestoreOptions.TXID`), superfly/ltx v0.5.1 (`Header`, `HeaderSize = 100`), `release.PutObjectFrom`, `objstore`.

**Spec:** `docs/superpowers/specs/2026-10-08-seeded-instances-design.md` rev 7: §4 in full (codex 17, 18, 19, R2-18, R2-19, R3-2, R5-1), §3.1 (the console writes the snapshot; residency), §6.1, §6.2, §7 (`--from`'s list cell, the `instance-seed` audit row). Index: `2026-10-08-seeded-instances-0-index.md`. Copy deck rows SD-N20 to SD-N47, SD-N114.

## Global Constraints

- Every user-facing string (CLI output, errors, console messages, docs prose) is copy-reviewed by Paul before it is written into code; implementation tasks use only strings from the copy deck. Copy voice: no em dashes; full stops and new sentences instead.
- CI cross-compiles darwin and windows: linux-only code needs `//go:build linux` plus a `!linux` stub.
- Local test commands: targeted tests (`go test ./internal/<pkg>/ -run TestX`), not the full suite in a loop. Inside the sandbox the default Go build cache may be read-only; if so use `GOCACHE=$TMPDIR/gocache` re-exported per command. Socket tests need a short TMPDIR (`TMPDIR=/tmp/g`). The local gate may need `GOFLAGS=-buildvcs=false`.
- Heavy loops run under `nice`; no -race full suite until the end of a plan.
- Production use needs nested boxes; the claim-armed path is refused here and left to #250 (spec §3.4).
- Commits end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- No new file in this series imports `internal/moves`. New sentences go in new files (`apiinstanceseed.go`, `seedscratch.go`), never in a file listed in `movesScanFiles` (`apiinstances.go`, `apidb.go`'s neighbour `authcli.go`, `server.go`, `cmd/console/main.go` are listed; `apiinstances.go`, `authcli.go` and `server.go` are also legacy-exempt, where `TestMovesLegacyExemptionsAreLegacy` fails on any new sentence).
- `TestClaimAuthoritySourceCensus` inventories console and `cmd/console` calls in its `selected` set; add `NewS3StoreIn` to that set and every new site (including any `Open` or `WithAppMutation` this plan writes in `internal/console`) to `internal/console/testdata/claim-authority-sites.txt`.
- The `instance` role reaches this door through `cliRoute`'s existing `svcrole.Allow(svcrole.Instance)` on `POST …/instances` (`authcli.go:660`). The db door's routes stay `svcrole.Set{}` (`authcli.go:690-691`), and `dbGate` keeps refusing every service principal (`apidb.go:110`).
- When a task wires a deck row, append its id to `seededWiredIDs` in `approved_seeded_copy_test.go` in the same commit.
- Write each deck sentence as exactly one string literal or one format string holding the row's text, with `%s` or `%d` at each `<placeholder>` and nothing else: no prefix, no trailing `\n`, no leading spaces. The gate's matcher (`movesRowSpoken`, `approved_moves_copy_test.go:811`) anchors both ends. Print with `fmt.Fprintln(w, sentence)` or a `"  %s\n"` format around a separately built sentence.

## Review Focus

1. A client that disconnects mid-restore must still leave nothing behind: the scratch directory removed, the reservation released, and the reserved record CASed to `aborted` under a context that is not the request's (which is already cancelled). Test in Task 5 (`TestFromDisconnectAbortsTheRecordAndCleansScratch`).
2. Two concurrent `--from` creates for the same app: the second gets 429 before it reads anything or writes a record; a third for another app proceeds until the deployment's two are busy. Test in Task 3 (`TestScratchLimitsPerAppAndDeployment`).
3. `--at` with a TXID older than the replica's oldest retained snapshot must answer "history before <txid> is no longer kept", not "nothing replicated" and not a 502. Test in Task 2 (`TestPlanRestoreTargetBeforeHistory`).
4. An app with private storage: an existing store for the new host's derived environment is refused unless its declared seed is this seed's ID, and no store of the source is read, bound or touched. Test in Task 5 (`TestFromPrivateStorageRules`).
5. A restore that overruns the size it reserved must be cancelled by the watcher and the record aborted. Test in Task 5 (`TestFromWatcherCancelsAnOvergrownRestore`).

---

## File structure

| path | responsibility |
|---|---|
| `internal/console/apidb.go` | `resolveDBSource` factored out of `dbGate` |
| `internal/dbdoor/restore.go` | `RestoreToTarget`, `ErrHistoryGone` |
| `internal/dbdoor/plan.go` | `PlanRestore`, `RestorePlan` |
| `internal/console/seeddoer.go` | `replicaDoer`: the db door's tails served in process |
| `internal/console/seedscratch.go`, `seedscratch_unix.go`, `seedscratch_windows.go` | the scratch reservation pool, the limits, free space, start-up cleanup |
| `internal/console/apiinstanceseed.go` | `createFrom` and its helpers |
| `internal/console/apiinstances.go` | the request's `from` field; the hand-off; the explicit-environment refusal |
| `internal/console/instanceprivatestore.go` | `instanceStoreProvisionFor(…, seedID)` |
| `internal/objstore/objstore.go` | `Declared.Seed` |
| `internal/console/server.go`, `cmd/console/main.go` | `Config.SeedData`, `Config.SeedScratchDir`, the pool at start |
| `instances_cli.go`, `apimode.go` | `--from`, `--at`, the client call, the SEED column |
| `docs/site/cli.md` | SD-N47 |

---

### Task 1: `resolveDBSource`

**Files:**
- Modify: `internal/console/apidb.go:110-188` (`dbGate`)
- Test: `internal/console/apidb_source_test.go`

**Interfaces:**
- Consumes: `resolveReplica`, `dbClassRefusal`, `dbClaim(ctx, g dbRequest, rec provision.Record) (hostclaim.Observed, error)`.
- Produces: `type dbSource struct{ rec provision.Record; prefix string; claim hostclaim.Observed }`; `(s *Server) resolveDBSource(ctx context.Context, acct *Account, actor, app, host string) (dbSource, error)`; sentinel `errSourceClass` (wrapping `dbClassRefusal`'s sentence) and `errSourceClaim` (wrapping the claim read's error). Its errors: `os.ErrNotExist` (no record), `ErrBadHost`, `errSourceClass`, `ErrPooled`, `ErrResidency`, `errSourceClaim`, or a read error. The checks, in order: the record exists; it is this account's and app's (the key path guarantees it, and `GetRecord` refuses a body that disagrees); its class (`dbClassRefusal`: an instance, not addr-backed, hibernating); not pooled and not on a fleet; residency; the versioned claim read when `s.cfg.HostClaim`.

`dbGate` keeps its order and every answer: person-only, membership, the rate limit, the bucket check, the host shape, then `resolveDBSource`, mapping each error exactly as it maps the same condition today.

- [ ] **Step 1: Write the failing test**

```go
package console

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

func TestResolveDBSource(t *testing.T) {
	fx, _ := instanceFixture(t, "code-db-source")
	m := titoManifest()
	m.Pool = ""
	enableInstances(t, fx, "titogo", m)
	fx.srv.cfg.Region = "ie"
	fx.srv.cfg.HibernatePrefix = "instances"
	acct, err := fx.st.AccountBySqid("bab")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	put := func(host string, mut func(*provision.Record)) {
		rec := provision.Record{Schema: 1, Host: host, Slug: strings.Split(host, ".")[0], App: "titogo", Account: "bab",
			Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC()}
		if mut != nil {
			mut(&rec)
		}
		if err := provision.CreateRecord(ctx, fx.rel, rec); err != nil {
			t.Fatal(err)
		}
	}
	put("acme.go.tito.io", nil)
	put("pooled.go.tito.io", func(r *provision.Record) { r.Pool = "tito" })
	put("far.go.tito.io", func(r *provision.Record) { r.Region = "uk" })
	put("addr.go.tito.io", func(r *provision.Record) { r.Addr = "127.0.0.1:9000" })

	src, err := fx.srv.resolveDBSource(ctx, acct, "alice@keymail.dev", "titogo", "acme.go.tito.io")
	if err != nil || src.prefix != "instances/acme.go.tito.io" || src.rec.Host != "acme.go.tito.io" {
		t.Fatalf("acme = %+v, %v", src, err)
	}
	for host, want := range map[string]error{
		"nope.go.tito.io":   os.ErrNotExist,
		"pooled.go.tito.io": ErrPooled,
		"far.go.tito.io":    ErrResidency,
		"addr.go.tito.io":   errSourceClass,
	} {
		if _, err := fx.srv.resolveDBSource(ctx, acct, "alice@keymail.dev", "titogo", host); !errors.Is(err, want) {
			t.Errorf("%s: err = %v, want %v", host, err, want)
		}
	}
}
```

`Store.AccountBySqid(sqid) (*Account, error)` is `store.go:991`.

- [ ] **Step 2: Run it to verify it fails**

Run: `go test ./internal/console/ -run TestResolveDBSource -count=1`
Expected: FAIL to compile: `fx.srv.resolveDBSource undefined`.

- [ ] **Step 3: Factor it out**

In `apidb.go`:

```go
var (
	errSourceClass = errors.New("db: not an instance the platform keeps a replica of")
	errSourceClaim = errors.New("db: the instance's claim could not be read")
)

// dbSource is a replica source both the db door and the --from door may
// read (seeded-instances spec §4, codex 17): a record of this account and
// app, an instance with a replica of its own, homed in this console's
// region, and, with claims on, its versioned claim.
type dbSource struct {
	rec    provision.Record
	prefix string
	claim  hostclaim.Observed
}

// resolveDBSource holds the source checks dbGate made inline. It does no
// authorization: dbGate keeps its person-only gate, and the --from door
// authorizes through cliRoute's instance role.
func (s *Server) resolveDBSource(ctx context.Context, acct *Account, actor, app, host string) (dbSource, error) {
	if !provision.ValidHostShape(host) {
		return dbSource{}, fmt.Errorf("%w: %q", ErrBadHost, host)
	}
	rec, err := provision.GetRecord(ctx, s.cfg.Releases, acct.Sqid, app, host)
	if err != nil {
		return dbSource{}, err // os.ErrNotExist passes through as itself
	}
	if msg := dbClassRefusal(*rec); msg != "" {
		return dbSource{rec: *rec}, fmt.Errorf("%w: %s", errSourceClass, msg)
	}
	prefix, err := s.resolveReplica(*rec, host)
	if err != nil {
		return dbSource{rec: *rec}, err
	}
	src := dbSource{rec: *rec, prefix: prefix}
	if s.cfg.HostClaim {
		if s.cfg.DBVersions == nil {
			return src, fmt.Errorf("%w: this console has no versioned database reader", errSourceClaim)
		}
		g := dbRequest{acct: acct, actor: actor, app: app, host: host}
		if src.claim, err = s.dbClaim(ctx, g, *rec); err != nil {
			return src, fmt.Errorf("%w: %w", errSourceClaim, err)
		}
		src.prefix = src.claim.Claim.Holder.Location
	}
	return src, nil
}
```

Rewrite `dbGate` from the record read on (`apidb.go:135`) to call it and keep every existing answer:

```go
	ctx := r.Context()
	src, err := s.resolveDBSource(ctx, acct, actor, app, host)
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, ErrBadHost):
		http.NotFound(w, r)
		return dbRequest{}, false
	case errors.Is(err, errSourceClass):
		jsonError(w, http.StatusConflict, dbClassRefusal(src.rec))
		return dbRequest{}, false
	case errors.Is(err, ErrPooled):
		jsonError(w, http.StatusConflict, fmt.Sprintf(
			"%s runs in the pool %s, so its data is on the pool's own server. carlos db cannot read it.", host, src.rec.Pool))
		return dbRequest{}, false
	case errors.Is(err, ErrResidency):
		jsonError(w, http.StatusConflict, s.dbResidencyRefusal(src.rec))
		return dbRequest{}, false
	case errors.Is(err, errSourceClaim):
		g := dbRequest{acct: acct, actor: actor, app: app, host: host}
		if s.cfg.DBVersions == nil {
			jsonError(w, http.StatusServiceUnavailable, "this console has no versioned database reader")
			return dbRequest{}, false
		}
		s.dbClaimFailure(w, r, g, errors.Unwrap(err))
		return dbRequest{}, false
	case err != nil:
		log.Printf("console: api db %s/%s/%s: read record: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not read the instance. Try again.")
		return dbRequest{}, false
	}
	if s.cfg.HostClaim {
		return dbRequest{claim: src.claim, acct: acct, actor: actor, app: app, host: host, prefix: src.prefix}, true
	}
	rd, err := s.dbReplica(ctx, src.prefix)
	if err != nil {
		log.Printf("console: api db %s/%s/%s: replica client: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not read the replica. Try again.")
		return dbRequest{}, false
	}
	return dbRequest{acct: acct, actor: actor, app: app, host: host, prefix: src.prefix, rd: rd}, true
```

`errors.Unwrap` of a `fmt.Errorf("%w: %w", …)` returns nil (it has two wrapped errors); store the claim error on `dbSource` instead if `dbClaimFailure` needs the original: add `claimErr error` to `dbSource`, set it beside the wrap, and pass `src.claimErr`. Every string above is `main`'s own, moved, not new: `TestMovesLegacyExemptionsAreLegacy` does not scan `apidb.go`.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/console/ -run 'TestResolveDBSource|TestAPIDB|TestDB|TestLeftover' -count=1`
Expected: PASS: every db door test passes unchanged.

- [ ] **Step 5: Commit**

```bash
git add internal/console/apidb.go internal/console/apidb_source_test.go
git commit -m "console: resolveDBSource, the db door's source checks, factored out (Plan 5 Task 1)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

### Task 2: Restore to a TXID, and the restore plan's exact size

**Files:**
- Modify: `internal/dbdoor/restore.go:64` (`RestoreTo`), `:132` (`restoreOnce`)
- Create: `internal/dbdoor/plan.go`
- Test: `internal/dbdoor/plan_test.go`, `internal/dbdoor/restore_test.go`

**Interfaces:**
- Consumes: `litestream.CalcRestorePlan(ctx, client ReplicaClient, txID ltx.TXID, timestamp time.Time, logger *slog.Logger) ([]*ltx.FileInfo, error)` (v0.5.14 `replica.go:1441`), `ltx.Header.UnmarshalBinary`, `ltx.HeaderSize`.
- Produces: `RestoreToTarget(ctx context.Context, c *Client, parent string, target uint64) (*Restored, error)` (target 0 is latest; `RestoreTo` becomes `RestoreToTarget(ctx, c, parent, 0)`); `ErrHistoryGone`; `type RestorePlan struct{ TXID uint64; LTXBytes int64; RestoredBytes int64; Files int }`; `PlanRestore(ctx context.Context, c *Client, target uint64) (RestorePlan, error)`.

`PlanRestore` asks litestream for the plan the restore will follow (a target at or past the latest transaction plans the latest copy, `Target` 0), then reads the first `ltx.HeaderSize` (100) bytes of the last planned file with a ranged open: its `Commit` (pages after its last transaction) times its `PageSize` is the restored database's size. `TXID` is the last file's `MaxTXID`, the transaction the restore will actually reach (it can be past the target: litestream applies whole files). With a target, litestream's "not available" errors mean the history before the target is gone (`ErrHistoryGone`); without one, nothing was replicated (`ErrNothingReplicated`).

- [ ] **Step 1: Write the failing tests**

`internal/dbdoor/plan_test.go`, on the package's own kit: `dbdoortest.Replicate(t, dir, batches)` (`dbdoortest/replica.go:31`, one L0 file per batch), `newTestDoor(t, src).do` (the in-process door `restore_test.go` uses) and `collect(t, c, level, seek)` (`client_test.go:235`):

```go
package dbdoor

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
)

func TestPlanRestoreSizesTheRestoreExactly(t *testing.T) {
	src := t.TempDir()
	dbdoortest.Replicate(t, src, 4)
	plan, err := PlanRestore(context.Background(), NewClient(newTestDoor(t, src).do), 0)
	if err != nil {
		t.Fatal(err)
	}
	r, err := RestoreToTarget(context.Background(), NewClient(newTestDoor(t, src).do), t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(r.Dir)
	st, err := os.Stat(r.Path)
	if err != nil {
		t.Fatal(err)
	}
	if plan.RestoredBytes != st.Size() || plan.TXID != r.TXID || plan.LTXBytes <= 0 || plan.Files == 0 {
		t.Fatalf("plan %+v, restored %d bytes at %d; want the plan's size and txid", plan, st.Size(), r.TXID)
	}
}

func TestRestoreToATargetTXID(t *testing.T) {
	src := t.TempDir()
	dbdoortest.Replicate(t, src, 4)
	files := collect(t, NewClient(newTestDoor(t, src).do), 0, 0)
	at := uint64(files[0].MaxTXID)
	r, err := RestoreToTarget(context.Background(), NewClient(newTestDoor(t, src).do), t.TempDir(), at)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(r.Dir)
	if r.TXID != at {
		t.Fatalf("restored to %d, want the first file's end %d", r.TXID, at)
	}
	if rows := countRows(t, r.Path); rows != dbdoortest.Rows {
		t.Fatalf("rows = %d, want one batch's %d", rows, dbdoortest.Rows)
	}
}

func TestPlanRestoreTargetBeforeHistory(t *testing.T) {
	src := t.TempDir()
	dbdoortest.Replicate(t, src, 4)
	files := collect(t, NewClient(newTestDoor(t, src).do), 0, 0)
	first := files[0]
	// The oldest file is gone (retention): history before its end is not kept.
	if err := os.Remove(litestream.LTXFilePath(src, 0, first.MinTXID, first.MaxTXID)); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanRestore(context.Background(), NewClient(newTestDoor(t, src).do), uint64(first.MinTXID)); !errors.Is(err, ErrHistoryGone) {
		t.Fatalf("a target before the oldest kept file: err = %v, want ErrHistoryGone", err)
	}
	if _, err := PlanRestore(context.Background(), NewClient(newTestDoor(t, t.TempDir()).do), 0); !errors.Is(err, ErrNothingReplicated) {
		t.Fatalf("an empty replica: err = %v, want ErrNothingReplicated", err)
	}
	_ = ltx.HeaderSize
}
```

(`countRows` is `restore_test.go`'s. Drop the `_ = ltx.HeaderSize` line and the `ltx` import if nothing else in the file needs it; `litestream.LTXFilePath(root, level, min, max)` is the file replica's own layout, `file/replica_client.go:90`.)

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/dbdoor/ -run 'TestPlanRestore|TestRestoreToATarget' -count=1`
Expected: FAIL to compile: `undefined: PlanRestore`.

- [ ] **Step 3: Add the target to the restore**

In `restore.go`:

```go
// ErrHistoryGone: a restore target older than the replica's retained
// history (seeded-instances spec §4 step 4).
var ErrHistoryGone = errors.New("dbdoor: history before the target is no longer kept")

func RestoreTo(ctx context.Context, c *Client, parent string) (*Restored, error) {
	return RestoreToTarget(ctx, c, parent, 0)
}

// RestoreToTarget is RestoreTo at a target transaction: 0 is the latest.
// It restores whole planned files, so the copy can reach past target;
// Restored.TXID says where it ended.
func RestoreToTarget(ctx context.Context, c *Client, parent string, target uint64) (*Restored, error) {
	// ... RestoreTo's body as it is, with two changes:
	//   err = restoreOnce(ctx, rec, out, target)
	//   case errors.Is(err, litestream.ErrNoSnapshots) || errors.Is(err, litestream.ErrTxNotAvailable):
	//       if target != 0 { return nil, ErrHistoryGone }
	//       return nil, ErrNothingReplicated
}

func restoreOnce(ctx context.Context, client litestream.ReplicaClient, out string, target uint64) error {
	opt := litestream.NewRestoreOptions()
	opt.OutputPath = out
	opt.TXID = ltx.TXID(target)
	return litestream.NewReplicaWithClient(nil, client).Restore(ctx, opt)
}
```

Move `RestoreTo`'s whole body into `RestoreToTarget` and make those two edits; nothing else in it changes (`spec §12`'s three conditions still hold: `Follow` stays false, the client is not a `ReplicaClientV3`, `CheckDB` runs after).

- [ ] **Step 4: Write `internal/dbdoor/plan.go`**

```go
package dbdoor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"
)

// RestorePlan is what a restore will read and produce, known before
// anything is downloaded (seeded-instances spec §4 step 5, codex R2-19).
type RestorePlan struct {
	TXID          uint64 // the last planned file's MaxTXID: where the restore ends
	LTXBytes      int64  // the planned files' compressed sizes, summed
	RestoredBytes int64  // the restored database's size: Commit pages times PageSize
	Files         int
	// Target is what to ask RestoreToTarget for: the requested target, or
	// 0 (latest) when the request is at or past the latest transaction,
	// which litestream would otherwise refuse as not available.
	Target uint64
}

// PlanRestore plans a restore to target (0: latest) through c and reads the
// header of the last planned file with a ranged open of its first
// ltx.HeaderSize bytes.
func PlanRestore(ctx context.Context, c *Client, target uint64) (RestorePlan, error) {
	if target != 0 {
		latest, err := PlanRestore(ctx, c, 0)
		if err != nil {
			return RestorePlan{}, err
		}
		if target >= latest.TXID {
			return latest, nil // at or past the end: the latest copy
		}
	}
	infos, err := litestream.CalcRestorePlan(ctx, c, ltx.TXID(target), time.Time{}, slog.Default())
	switch {
	case errors.Is(err, litestream.ErrTxNotAvailable) || errors.Is(err, litestream.ErrNoSnapshots):
		if target != 0 {
			return RestorePlan{}, ErrHistoryGone
		}
		return RestorePlan{}, ErrNothingReplicated
	case err != nil:
		return RestorePlan{}, err
	case len(infos) == 0:
		return RestorePlan{}, ErrNothingReplicated
	}
	p := RestorePlan{Target: target}
	for _, f := range infos {
		p.LTXBytes += f.Size
	}
	p.Files = len(infos)
	last := infos[len(infos)-1]
	p.TXID = uint64(last.MaxTXID)
	rc, err := c.OpenLTXFile(ctx, last.Level, last.MinTXID, last.MaxTXID, 0, ltx.HeaderSize)
	if err != nil {
		return RestorePlan{}, fmt.Errorf("dbdoor: read the last planned file's header: %w", err)
	}
	defer rc.Close()
	buf := make([]byte, ltx.HeaderSize)
	if _, err := io.ReadFull(rc, buf); err != nil {
		return RestorePlan{}, fmt.Errorf("dbdoor: read the last planned file's header: %w", err)
	}
	var h ltx.Header
	if err := h.UnmarshalBinary(buf); err != nil {
		return RestorePlan{}, fmt.Errorf("dbdoor: the last planned file's header: %w", err)
	}
	p.RestoredBytes = int64(h.Commit) * int64(h.PageSize)
	return p, nil
}
```

- [ ] **Step 5: Run the tests to verify they pass**

Run: `go test ./internal/dbdoor/ -count=1`
Expected: PASS: the new tests and every existing `RestoreTo` test.

- [ ] **Step 6: Commit**

```bash
git add internal/dbdoor/
git commit -m "dbdoor: restore to a TXID and plan a restore's exact size (Plan 5 Task 2)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

### Task 3: The scratch reservation pool and the shared limits

**Files:**
- Create: `internal/console/seedscratch.go`, `internal/console/seedscratch_unix.go` (`//go:build !windows`), `internal/console/seedscratch_windows.go` (`//go:build windows`), `internal/console/seedscratch_test.go`
- Modify: `internal/console/server.go` (`Config.SeedScratchDir`, `Server.seedScratch`, `NewServer` clears the directory and builds the pool)

**Interfaces:**
- Produces: `type seedScratch struct{…}`; `newSeedScratch(dir string, free func(string) (int64, error)) *seedScratch`; `(p *seedScratch) reserve(appKey string, bytes int64) (release func(), ref *doorRefusal)`; `(p *seedScratch) dir() string`; `clearSeedScratch(dir string) error`; `scratchFree(dir string) (int64, error)` (unix: `syscall.Statfs`, `Bavail * Bsize`; windows: an error); `Config.SeedScratchDir string`.

The pool (spec §4 step 5): capacity is the scratch filesystem's free space less 1 GiB, read at start and re-read whenever nothing is reserved; a reservation that does not fit is 507 (SD-N27); at most one reservation per app (429, SD-N28) and two across the deployment (429, SD-N29); every reservation is released exactly once by the returned func.

- [ ] **Step 1: Write the failing tests**

```go
package console

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestScratchLimitsPerAppAndDeployment(t *testing.T) {
	p := newSeedScratch(t.TempDir(), func(string) (int64, error) { return 100 << 30, nil })
	rel1, ref := p.reserve("bab/titogo", 1<<30)
	if ref != nil {
		t.Fatalf("first: %+v", ref)
	}
	if _, ref := p.reserve("bab/titogo", 1<<30); ref == nil || ref.Status != http.StatusTooManyRequests {
		t.Fatalf("second for the same app: %+v, want 429", ref)
	}
	rel2, ref := p.reserve("bab/kass", 1<<30)
	if ref != nil {
		t.Fatalf("another app: %+v", ref)
	}
	if _, ref := p.reserve("bab/blog", 1<<30); ref == nil || ref.Status != http.StatusTooManyRequests {
		t.Fatalf("a third across the deployment: %+v, want 429", ref)
	}
	rel1()
	rel1() // releasing twice is harmless
	if rel3, ref := p.reserve("bab/blog", 1<<30); ref != nil {
		t.Fatalf("after a release: %+v", ref)
	} else {
		rel3()
	}
	rel2()
}

func TestScratchCapacityIsFreeSpaceLessAGiB(t *testing.T) {
	free := int64(5 << 30)
	reads := 0
	p := newSeedScratch(t.TempDir(), func(string) (int64, error) { reads++; return free, nil })
	if _, ref := p.reserve("a/x", 4<<30+1); ref == nil || ref.Status != http.StatusInsufficientStorage {
		t.Fatalf("over capacity: %+v, want 507", ref)
	}
	rel, ref := p.reserve("a/x", 4<<30)
	if ref != nil {
		t.Fatalf("at capacity: %+v", ref)
	}
	if _, ref := p.reserve("a/y", 1); ref == nil || ref.Status != http.StatusInsufficientStorage {
		t.Fatalf("a full pool: %+v, want 507", ref)
	}
	rel()
	free = 2 << 30 // the disk filled from elsewhere; an empty pool re-reads it
	if _, ref := p.reserve("a/x", 2<<30); ref == nil || ref.Status != http.StatusInsufficientStorage {
		t.Fatalf("after a re-read: %+v, want 507", ref)
	}
	if reads < 2 {
		t.Fatalf("free space read %d times, want a re-read when the pool emptied", reads)
	}
}

func TestClearSeedScratch(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "scratch", "seeds")
	os.MkdirAll(filepath.Join(dir, "from-123"), 0o700)
	os.WriteFile(filepath.Join(dir, "canary.go.tito.io.db"), []byte("spool"), 0o600)
	if err := clearSeedScratch(dir); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) != 0 {
		t.Fatalf("after clear: %v, %v", ents, err)
	}
	st, _ := os.Stat(dir)
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("mode %v, want 0700", st.Mode().Perm())
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/console/ -run 'TestScratch|TestClearSeedScratch' -count=1`
Expected: FAIL to compile.

- [ ] **Step 3: Write the pool**

`internal/console/seedscratch.go`:

```go
package console

import (
	"fmt"
	"net/http"
	"os"
	"sync"
)

// seedScratch is the console's one scratch reservation pool, shared by
// --from restores and import spools (seeded-instances spec §4 step 5,
// §5.2): an in-process counter over <console data>/scratch/seeds/, and the
// per-app and deployment limits on how many run at once.
type seedScratch struct {
	root string
	free func(string) (int64, error)

	mu       sync.Mutex
	capacity int64
	used     int64
	running  int
	perApp   map[string]bool
}

const (
	seedScratchSlack     = 1 << 30 // capacity is free space less this
	seedScratchPerApp    = 1
	seedScratchAllApps   = 2
)

func newSeedScratch(root string, free func(string) (int64, error)) *seedScratch {
	p := &seedScratch{root: root, free: free, perApp: map[string]bool{}, capacity: -1}
	p.readCapacity()
	return p
}

func (p *seedScratch) dir() string { return p.root }

// readCapacity is called with p.mu held, or before the pool is shared.
func (p *seedScratch) readCapacity() {
	n, err := p.free(p.root)
	if err != nil {
		p.capacity = 0
		return
	}
	p.capacity = max(n-seedScratchSlack, 0)
}

// reserve takes bytes for appKey (account/app), or answers why not. The
// returned release is safe to call more than once.
func (p *seedScratch) reserve(appKey string, bytes int64) (func(), *doorRefusal) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.perApp[appKey] {
		app := appKey
		if i := lastSlash(appKey); i >= 0 {
			app = appKey[i+1:]
		}
		return nil, &doorRefusal{http.StatusTooManyRequests, fmt.Sprintf("another copy or upload is running for %s. Try again when it finishes.", app)}
	}
	if p.running >= seedScratchAllApps {
		return nil, &doorRefusal{http.StatusTooManyRequests, "the console is already running two copies or uploads. Try again in a few minutes."}
	}
	if p.used == 0 {
		p.readCapacity()
	}
	if bytes > p.capacity-p.used {
		return nil, &doorRefusal{http.StatusInsufficientStorage, "the console has no room for this right now. Try again later."}
	}
	p.used += bytes
	p.running++
	p.perApp[appKey] = true
	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.used -= bytes
			p.running--
			delete(p.perApp, appKey)
		})
	}, nil
}

func lastSlash(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '/' {
			return i
		}
	}
	return -1
}

// clearSeedScratch empties the scratch directory at console start (spec §4
// "Cleanup", §5.2): whatever a crashed restore or spool left is gone before
// the pool counts free space.
func clearSeedScratch(dir string) error {
	if dir == "" {
		return nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}
```

Use `strings.LastIndex` instead of `lastSlash` if you prefer; the deck's `<app>` is the app name alone.

`internal/console/seedscratch_unix.go`:

```go
//go:build !windows

package console

import "syscall"

// scratchFree is the bytes available to the console on dir's filesystem.
// Bavail times Bsize, multiplied once here (Bsize is int64 on Linux and
// uint32 on darwin, internal/host/statfs_unix.go's note).
func scratchFree(dir string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return int64(uint64(st.Bavail) * uint64(st.Bsize)), nil
}
```

`internal/console/seedscratch_windows.go`:

```go
//go:build windows

package console

import "errors"

// scratchFree: the console does not run on Windows; the pool then has no
// capacity and every seed door answers 507.
func scratchFree(string) (int64, error) { return 0, errors.New("no free-space reading on windows") }
```

In `server.go`: add `SeedScratchDir string` to `Config` (doc: "<console data>/scratch/seeds: --from restores and import spools; cleared at start. Empty: the seed doors answer 507."), a `seedScratch *seedScratch` field on `Server`, and in `NewServer`, where it builds its other per-process state:

```go
	if cfg.SeedScratchDir != "" {
		if err := clearSeedScratch(cfg.SeedScratchDir); err != nil {
			log.Printf("console: seed scratch %s: %v (the seed doors will refuse)", cfg.SeedScratchDir, err)
		}
	}
	s.seedScratch = newSeedScratch(cfg.SeedScratchDir, func(dir string) (int64, error) {
		if dir == "" {
			return 0, errors.New("no seed scratch directory")
		}
		return scratchFree(dir)
	})
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/console/ -run 'TestScratch|TestClearSeedScratch' -count=1 && GOOS=windows go build ./internal/console/ && GOOS=darwin go build ./internal/console/`
Expected: PASS and clean builds.

- [ ] **Step 5: Wire SD-N27 to SD-N29 and commit**

Append `"SD-N27", "SD-N28", "SD-N29"`; run `go test . -run TestSeededWiredCopyIsApplied -count=1`.

```bash
git add internal/console/seedscratch*.go internal/console/server.go approved_seeded_copy_test.go
git commit -m "console: the seed scratch reservation pool and its limits (Plan 5 Task 3)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

### Task 4: The console's own door, and the store marked with the seed

**Files:**
- Create: `internal/console/seeddoer.go`, `internal/console/seeddoer_test.go`
- Modify: `internal/objstore/objstore.go` (`Declared`), `internal/console/instanceprivatestore.go:176` (`instanceStoreProvision` becomes a wrapper)
- Test: `internal/console/instanceprivatestore_test.go`

**Interfaces:**
- Consumes: `replicaReader`, `parseDBLevel`, `dbdoor.ListResponse`, `dbdoor.ParseSpan`, `dbdoor.ParseRange`.
- Produces: `replicaDoer(rd replicaReader) dbdoor.Doer`; `objstore.Declared.Seed string` (`json:"seed,omitempty"`); `(s *Server) instanceStoreProvisionFor(ctx, w, acct *Account, app, env, actor, seedID string) (*objstore.Record, bool)`; `seedOwnsStore(rec *objstore.Record, seedID string) bool`.

The seed `ID` goes on the store record's `Declared` block, which the console itself writes before the grant walk (`instanceprivatestore.go:237-249`), rather than on `GrantBlock`, which `objstore.GrantIn`'s shared walk writes for every grant path. A store "exists" when its record has a `Grant` or `Provisioned` block. A seeded create may use an existing store only when `Declared.Seed` is this seed's ID; a declared-only record (no estate) is re-declared for this seed.

- [ ] **Step 1: Write the failing tests**

`internal/console/seeddoer_test.go`:

```go
package console

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	lsfile "github.com/benbjohnson/litestream/file"

	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
)

func TestReplicaDoerRestoresLikeTheDoor(t *testing.T) {
	root := t.TempDir()
	dbdoortest.Replicate(t, root, 25)
	c := dbdoor.NewClient(replicaDoer(lsfile.NewReplicaClient(root)))
	plan, err := dbdoor.PlanRestore(context.Background(), c, 0)
	if err != nil {
		t.Fatal(err)
	}
	r, err := dbdoor.RestoreToTarget(context.Background(), c, t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(r.Dir)
	st, _ := os.Stat(r.Path)
	if st.Size() != plan.RestoredBytes || r.TXID != plan.TXID {
		t.Fatalf("restored %d at %d; plan %+v", st.Size(), r.TXID, plan)
	}
	_ = filepath.Join
}
```

(`dbdoortest.Replicate(t testing.TB, dir string, batches int) string`, `dbdoortest/replica.go:31`.)

In `instanceprivatestore_test.go`, add:

```go
func TestSeedOwnsStore(t *testing.T) {
	id := "sd_aaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, c := range []struct {
		rec  *objstore.Record
		want bool
	}{
		{nil, true},                                    // no store: this seed may make one
		{&objstore.Record{Declared: &objstore.Declared{}}, true}, // declared only: no estate yet
		{&objstore.Record{Declared: &objstore.Declared{Seed: id}, Grant: &objstore.GrantBlock{}}, true},
		{&objstore.Record{Declared: &objstore.Declared{Seed: "sd_bbbbbbbbbbbbbbbbbbbbbbbbbb"}, Grant: &objstore.GrantBlock{}}, false},
		{&objstore.Record{Declared: &objstore.Declared{}, Provisioned: &objstore.Provisioned{}}, false},
	} {
		if got := seedOwnsStore(c.rec, id); got != c.want {
			t.Errorf("seedOwnsStore(%+v) = %v, want %v", c.rec, got, c.want)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/console/ -run 'TestReplicaDoerRestoresLikeTheDoor|TestSeedOwnsStore' -count=1`
Expected: FAIL to compile.

- [ ] **Step 3: Write `seeddoer.go`**

```go
package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"

	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/dbdoor"
)

// replicaDoer serves the db door's two tails (ListTail, GetTail) from rd in
// process, so the console's own --from restore runs through
// dbdoor.RestoreToTarget: its retry, its private 0700 directory, its
// CheckDB, the same code carlos db pull runs (seeded-instances spec §4
// step 6).
func replicaDoer(rd replicaReader) dbdoor.Doer {
	return func(ctx context.Context, tail string, h http.Header) (*http.Response, error) {
		rest, ok := strings.CutPrefix(tail, "/ltx/")
		if !ok {
			return status(http.StatusNotFound, nil), nil
		}
		parts := strings.Split(rest, "/")
		level, ok := parseDBLevel(parts[0])
		if !ok || len(parts) > 2 {
			return status(http.StatusNotFound, nil), nil
		}
		if len(parts) == 1 {
			itr, err := rd.LTXFiles(ctx, level, 0, false)
			if err != nil {
				return nil, err
			}
			out := dbdoor.ListResponse{Files: []dbdoor.LTXFile{}}
			for itr.Next() {
				f := itr.Item()
				out.Files = append(out.Files, dbdoor.LTXFile{Level: level, MinTXID: uint64(f.MinTXID), MaxTXID: uint64(f.MaxTXID), Size: f.Size, CreatedAt: f.CreatedAt})
			}
			err = errors.Join(itr.Err(), itr.Close())
			if err != nil {
				return nil, err
			}
			sort.Slice(out.Files, func(i, j int) bool { return out.Files[i].MinTXID < out.Files[j].MinTXID })
			body, _ := json.Marshal(out)
			return status(http.StatusOK, io.NopCloser(bytes.NewReader(body))), nil
		}
		lo, hi, err := dbdoor.ParseSpan(parts[1])
		if err != nil {
			return status(http.StatusNotFound, nil), nil
		}
		off, size, err := dbdoor.ParseRange(h.Get("Range"))
		if err != nil {
			return status(http.StatusRequestedRangeNotSatisfiable, nil), nil
		}
		rc, err := rd.OpenLTXFile(ctx, level, ltx.TXID(lo), ltx.TXID(hi), off, size)
		if errors.Is(err, os.ErrNotExist) {
			return status(http.StatusNotFound, nil), nil
		}
		if err != nil {
			return nil, err
		}
		code := http.StatusOK
		if h.Get("Range") != "" {
			code = http.StatusPartialContent
		}
		return status(code, rc), nil
	}
}

func status(code int, body io.ReadCloser) *http.Response {
	if body == nil {
		body = io.NopCloser(strings.NewReader(""))
	}
	return &http.Response{StatusCode: code, Header: http.Header{}, Body: body}
}
```

- [ ] **Step 4: Mark the store with the seed**

In `internal/objstore/objstore.go`, `Declared` gains:

```go
	// Seed is the seed id that created this store (seeded-instances spec §4
	// Storage, codex R5-1, R6-1): only a retry of that seed may use it, and
	// only that seed's abort may tear it down. Empty for every other store.
	Seed string `json:"seed,omitempty"`
```

In `instanceprivatestore.go`, rename `instanceStoreProvision`'s body to `instanceStoreProvisionFor(ctx, w, acct, app, env, actor, seedID string)` and keep `instanceStoreProvision(ctx, w, acct, app, env, actor)` as `return s.instanceStoreProvisionFor(ctx, w, acct, app, env, actor, "")`. Inside, replace the `if rec.Declared == nil { … }` block with:

```go
	redeclare := rec.Declared == nil
	if seedID != "" && rec.Declared != nil && rec.Grant == nil && rec.Provisioned == nil && rec.Declared.Seed != seedID {
		redeclare = true // a declared-only record holds no estate: this seed takes it
	}
	if redeclare {
		rec.Declared = &objstore.Declared{EnvPrefix: prefix, At: time.Now().UTC(), By: actor, Seed: seedID}
		// ... the existing PutIn and its two error answers, unchanged
	}
```

and add, beside it:

```go
// seedOwnsStore reports whether a seeded create may use rec (spec §4
// Storage): there is no store, the record holds no estate yet, or the
// estate was made by this very seed.
func seedOwnsStore(rec *objstore.Record, seedID string) bool {
	if rec == nil || (rec.Grant == nil && rec.Provisioned == nil) {
		return true
	}
	return rec.Declared != nil && rec.Declared.Seed == seedID
}
```

The refusal sentence for a store that is not this seed's (SD-N34) is spoken by `createFrom` (Task 5), which checks `seedOwnsStore` before it reserves the record.

- [ ] **Step 5: Run the tests to verify they pass**

Run: `go test ./internal/console/ -run 'TestReplicaDoer|TestSeedOwnsStore|TestInstanceStore|TestPrivateStore' -count=1 && go test ./internal/objstore/ -count=1`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/console/seeddoer.go internal/console/seeddoer_test.go internal/console/instanceprivatestore.go internal/console/instanceprivatestore_test.go internal/objstore/objstore.go
git commit -m "console: the in-process replica door and stores marked with their seed (Plan 5 Task 4)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

### Task 5: `createFrom`

**Files:**
- Create: `internal/console/apiinstanceseed.go`, `internal/console/apiinstanceseed_test.go`
- Modify: `internal/console/apiinstances.go` (the request struct `:655-699`; the explicit-environment refusal before the `m.PrivateStorage` block `:1096`; the hand-off after `leftoverReplicaRefusal` `:1169`)
- Modify: `internal/console/server.go` (`Config.SeedData release.Store`), `cmd/console/main.go` (`SeedData`, `SeedScratchDir`), `internal/console/testdata/claim-authority-sites.txt`, `internal/console/claim_authority_census_test.go` (`"NewS3StoreIn": true`)

**Interfaces:**
- Consumes: Tasks 1 to 4; `seedRegionReady(ctx, region, false)` (Plan 3); `provision.CreateRecord`, `SetRecordSeed`, `SeedPublishReplica`, `SeedAbort`; `seeds.NewID`, `seeds.SnapshotKey`, `seeds.MaxBytes`; `release.PutObjectFrom`; `objstore.GetIn`; `storeBucketName`; `s.dbReplica`; `s.auditActivity`; `s.bumpSerial`; `recordView`.
- Produces: the create body's `"from": {"host": "<source>", "txid": N}`; `type seedFromReq struct{ Host string; TXID uint64 }`; `type seedCreate struct{ acct *Account; app, principal, message string; m *provision.Manifest; rec provision.Record; placed, regionFrom string }`; `(s *Server) createFrom(w, r, c seedCreate, from seedFromReq)`; `seedStoreRefusal(ctx, c seedCreate, seedID string) *doorRefusal` (Plan 6 reuses it); `seedCommonRefusal(req …) *doorRefusal` (kind, addrs, role); `restoreWatch` (the size watcher); `Config.SeedData release.Store`.

The door's steps, in order (spec §4):

1. In `handleAPIInstanceCreate`: the body's `from` (and Plan 6's `import`) are seed doors. Before the shape fields are used, `seedCommonRefusal` refuses `kind` other than `""`/`instance`, any `addrs`, any `role` or `replicas` (400, SD-N36). Before the `m.PrivateStorage` block, a seed door on an app with private storage and a non-empty `environment` is refused (409, SD-N33). After `leftoverReplicaRefusal` (so every ordinary check has run), the handler calls `createFrom` and returns.
2. `createFrom`: `placed != ""` or `m.Pool != ""` → 409 SD-N37. `s.cfg.SeedData == nil` or `s.cfg.HibernateBucket == ""` → 503 SD-N38. A `txid` of 0 on the wire means latest; the CLI refuses a non-positive `--at` (SD-N40).
3. `seedRegionReady(ctx, rec.Region, false)`.
4. `resolveDBSource`: not found → 409 SD-N20; class → 409 SD-N23; pooled → 409 SD-N21; fleet (residency with a fleet region) → 409 SD-N22; residency → 409 with `s.dbResidencyRefusal(src.rec)` (the existing sentence); claim → 409 SD-N8 (unreachable, `seedRegionReady` refused first); other → 502 SD-N39.
5. The source's region must equal the new record's: otherwise 409 SD-N35.
6. `client := dbdoor.NewClient(replicaDoer(rd))`; `plan := dbdoor.PlanRestore(ctx, client, from.TXID)`: `ErrHistoryGone` → 409 SD-N24 (with the txid); `ErrNothingReplicated` → 409 SD-N25; other → 502 SD-N39.
7. `plan.RestoredBytes > seeds.MaxBytes` → 413 SD-N26. Reserve `plan.RestoredBytes + plan.LTXBytes` from the pool under `acct.Sqid+"/"+app`; refusal as the pool answers; release on every exit (`defer`).
8. Mint the seed `ID`. With private storage: `objstore.GetIn(ctx, s.cfg.Releases, acct.Sqid, app, rec.Environment)`; `!seedOwnsStore` → 409 SD-N34 naming `rec.Environment` and `storeBucketName`.
9. Reserve the record: `rec.Seed = &provision.SeedSource{ID, Kind: replica, From: source, State: reserving, By: principal, At: now}`; `provision.CreateRecord`; CAS conflict → 409 with the existing "instance <host> already exists".
10. From here every failure aborts: `abort := func() { provision.SetRecordSeed(context.WithoutCancel(r.Context()), …, provision.SeedAbort(id)) }`.
11. With private storage: `s.instanceStoreProvisionFor(ctx, w, acct, app, rec.Environment, principal, id)`; on refusal (it has answered) abort and return.
12. Restore: a fresh `os.MkdirTemp(s.seedScratch.dir(), "from-")` removed by `defer`; `rctx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)`; `restoreWatch(rctx, cancel, dir, plan.RestoredBytes)` stats `dir/carlos-db-*/replica.db` every second and cancels when it grows past the reservation; `dbdoor.RestoreToTarget(rctx, client, dir, from.TXID)`. Errors: the watcher fired → 413 SD-N32; deadline → 504 SD-N31; `ErrCheckFailed` → 422 SD-N30; the client went away → no answer; `ErrHistoryGone` → 409 SD-N24; other → 502 SD-N39. Each aborts.
13. Hash the restored file (sha256, size); `release.PutObjectFrom(ctx, s.cfg.SeedData, seeds.SnapshotKey(host, id), f, size, "")`; failure → abort, 502 SD-N39.
14. Publish: `provision.SetRecordSeed(…, provision.SeedPublishReplica(id, strconv.FormatUint(restored.TXID, 10), sha, size))`; failure → abort, 502 SD-N39.
15. Audit `instance-seed` (SD-N41, the `Message` the caller gave), `bumpSerial`, 201 with `recordView(published)` and `RegionFrom`/`RegionName` as the ordinary create sets them.

- [ ] **Step 1: Write the failing tests**

`internal/console/apiinstanceseed_test.go` (the fixture builds an app without a pool, the source record, a file replica for it, and a ready home region):

```go
package console

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	lsfile "github.com/benbjohnson/litestream/file"

	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

type fromFixture struct {
	fx    *consoleFixture
	token string
	data  release.Store
	url   string
}

func newFromFixture(t *testing.T, txns int) fromFixture {
	t.Helper()
	fx, token := instanceFixture(t, "code-from")
	m := titoManifest()
	m.Pool = ""
	m.Regions = nil
	enableInstances(t, fx, "titogo", m)
	fx.srv.cfg.HibernateBucket = "data-test"
	fx.srv.cfg.HibernatePrefix = "instances"
	fx.srv.cfg.Region = ""
	data := release.NewDirStore(t.TempDir())
	fx.srv.cfg.SeedData = data
	scratch := filepath.Join(t.TempDir(), "scratch", "seeds")
	if err := clearSeedScratch(scratch); err != nil {
		t.Fatal(err)
	}
	fx.srv.seedScratch = newSeedScratch(scratch, func(string) (int64, error) { return 64 << 30, nil })
	root := t.TempDir()
	dbdoortest.Replicate(t, filepath.Join(root, "instances", "acme.go.tito.io"), txns)
	fx.srv.dbReplica = func(_ context.Context, prefix string) (replicaReader, error) {
		return lsfile.NewReplicaClient(filepath.Join(root, prefix)), nil
	}
	if err := provision.CreateRecord(context.Background(), fx.rel, provision.Record{Schema: 1, Host: "acme.go.tito.io",
		Slug: "acme", App: "titogo", Account: "bab", Channel: "stable", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	publishSeedsFloorFx(t, fx, "v0.27.0")
	seedReadyBox(t, fx, "kass-1", "", 1, "v0.27.0", "v0.27.0", "nested", false)
	return fromFixture{fx: fx, token: token, data: data, url: instancesURL(fx, "bab", "titogo")}
}

func (f fromFixture) create(t *testing.T, body string) (int, map[string]any) {
	t.Helper()
	code, _, raw := rawReq(t, http.MethodPost, f.url, f.token, body)
	var out map[string]any
	_ = json.Unmarshal([]byte(raw), &out)
	return code, out
}

func TestFromCreatesAReadySeededInstance(t *testing.T) {
	f := newFromFixture(t, 30)
	code, out := f.create(t, `{"host":"canary.go.tito.io","from":{"host":"acme.go.tito.io"}}`)
	if code != http.StatusCreated {
		t.Fatalf("create = %d %v", code, out)
	}
	rec, err := provision.GetRecord(context.Background(), f.fx.rel, "bab", "titogo", "canary.go.tito.io")
	if err != nil || rec.Seed == nil || rec.Seed.State != seeds.StateReady || rec.Seed.Kind != seeds.KindReplica ||
		rec.Seed.From != "acme.go.tito.io" || rec.Seed.TXID == "" || rec.Seed.Bytes == 0 || len(rec.Seed.SHA256) != 64 {
		t.Fatalf("record seed = %+v, %v", rec.Seed, err)
	}
	if _, _, err := f.data.Get(context.Background(), seeds.SnapshotKey(rec.Host, rec.Seed.ID)); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if ents, _ := os.ReadDir(f.fx.srv.seedScratch.dir()); len(ents) != 0 {
		t.Fatalf("scratch left behind: %v", ents)
	}
	if rel, ref := f.fx.srv.seedScratch.reserve("bab/titogo", 1); ref != nil {
		t.Fatalf("the reservation was not released: %+v", ref)
	} else {
		rel()
	}
}

func TestFromRefusals(t *testing.T) {
	f := newFromFixture(t, 30)
	for _, c := range []struct {
		body string
		code int
		want string
	}{
		{`{"host":"c1.go.tito.io","from":{"host":"nope.go.tito.io"}}`, http.StatusConflict, "no instance nope.go.tito.io in titogo"},
		{`{"host":"c2.go.tito.io","kind":"static","from":{"host":"acme.go.tito.io"}}`, http.StatusBadRequest, "ordinary instance"},
		{`{"host":"c3.go.tito.io","from":{"host":"acme.go.tito.io","txid":1}}`, http.StatusCreated, ""},
		{`{"host":"c4.go.tito.io","from":{"host":"acme.go.tito.io","txid":999999}}`, http.StatusCreated, ""}, // past the end: the latest copy (RestorePlan.Target 0)
	} {
		code, out := f.create(t, c.body)
		if code != c.code || (c.want != "" && !strings.Contains(str(t, out, "error"), c.want)) {
			t.Errorf("%s = %d %v, want %d %q", c.body, code, out, c.code, c.want)
		}
	}
}

func TestFromRefusedBeforeTheFloor(t *testing.T) {
	f := newFromFixture(t, 10)
	seedReadyBox(t, f.fx, "kass-1", "", 0, "v0.27.0", "v0.27.0", "nested", false)
	code, out := f.create(t, `{"host":"canary.go.tito.io","from":{"host":"acme.go.tito.io"}}`)
	if code != http.StatusConflict || !strings.Contains(str(t, out, "error"), "below the seeds floor") {
		t.Fatalf("= %d %v", code, out)
	}
	if _, err := provision.GetRecord(context.Background(), f.fx.rel, "bab", "titogo", "canary.go.tito.io"); err == nil {
		t.Fatal("a record was written before the floor check")
	}
}

func TestFromTooLarge(t *testing.T) {
	f := newFromFixture(t, 10)
	old := seedMaxBytes
	seedMaxBytes = 1024 // the test's database is larger than 1 KiB
	defer func() { seedMaxBytes = old }()
	code, out := f.create(t, `{"host":"canary.go.tito.io","from":{"host":"acme.go.tito.io"}}`)
	if code != http.StatusRequestEntityTooLarge || !strings.Contains(str(t, out, "error"), "over the 4 GiB limit") {
		t.Fatalf("= %d %v", code, out)
	}
}

func TestFromWatcherCancelsAnOvergrownRestore(t *testing.T) {
	f := newFromFixture(t, 30)
	oldPlan := planRestore
	planRestore = func(ctx context.Context, c *dbdoor.Client, target uint64) (dbdoor.RestorePlan, error) {
		p, err := oldPlan(ctx, c, target)
		p.RestoredBytes = 1 // reserve far less than the restore will write
		return p, err
	}
	defer func() { planRestore = oldPlan }()
	code, out := f.create(t, `{"host":"canary.go.tito.io","from":{"host":"acme.go.tito.io"}}`)
	if code != http.StatusRequestEntityTooLarge || !strings.Contains(str(t, out, "error"), "grew past its planned size") {
		t.Fatalf("= %d %v", code, out)
	}
	rec, err := provision.GetRecord(context.Background(), f.fx.rel, "bab", "titogo", "canary.go.tito.io")
	if err != nil || rec.Seed == nil || rec.Seed.State != seeds.StateAborted {
		t.Fatalf("record after an overgrown restore = %+v, %v; want aborted", rec, err)
	}
}

func TestFromDisconnectAbortsTheRecordAndCleansScratch(t *testing.T) {
	f := newFromFixture(t, 30)
	ctx, cancel := context.WithCancel(context.Background())
	oldRestore := restoreToTarget
	restoreToTarget = func(rctx context.Context, c *dbdoor.Client, parent string, target uint64) (*dbdoor.Restored, error) {
		cancel() // the client goes away mid-restore
		<-rctx.Done()
		return nil, rctx.Err()
	}
	defer func() { restoreToTarget = oldRestore }()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, f.url, strings.NewReader(`{"host":"canary.go.tito.io","from":{"host":"acme.go.tito.io"}}`))
	req.Header.Set("Authorization", "Bearer "+f.token)
	_, _ = http.DefaultClient.Do(req)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rec, err := provision.GetRecord(context.Background(), f.fx.rel, "bab", "titogo", "canary.go.tito.io")
		if err == nil && rec.Seed != nil && rec.Seed.State == seeds.StateAborted {
			if ents, _ := os.ReadDir(f.fx.srv.seedScratch.dir()); len(ents) == 0 {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("a disconnected --from did not abort its record and clear its scratch")
}

func TestFromPrivateStorageRules(t *testing.T) {
	f := newFromFixture(t, 10)
	m := titoManifest()
	m.Pool = ""
	m.Regions = nil
	m.PrivateStorage = true
	enableInstances(t, f.fx, "titogo", m)
	code, out := f.create(t, `{"host":"canary.go.tito.io","environment":"acme","from":{"host":"acme.go.tito.io"}}`)
	if code != http.StatusConflict || !strings.Contains(str(t, out, "error"), "own environment and an empty store") {
		t.Fatalf("explicit environment = %d %v", code, out)
	}
	// A store already provisioned for the derived environment, by no seed.
	putStoreRecord(t, f.fx, "titogo", "canary", `{"schema":1,"declared":{"env_prefix":"S3","at":"2026-10-08T09:00:00Z","by":"x"},"grant":{"backend":"aws","bucket":"carlos-bab-titogo-canary","source":"account-approval","at":"2026-10-08T09:00:00Z","by":"x"}}`)
	code, out = f.create(t, `{"host":"canary.go.tito.io","from":{"host":"acme.go.tito.io"}}`)
	if code != http.StatusConflict || !strings.Contains(str(t, out, "error"), "already has a store (carlos-bab-titogo-canary)") {
		t.Fatalf("an existing store = %d %v", code, out)
	}
}
```

`putStoreRecord(t, fx, app, env, body)` writes `apps/bab/<app>/stores/<env>.json` with `fx.rel.Put` (add it to the test file if no such helper exists; the key is `objstore.KeyIn("bab", app, env)`). The seams the tests swap are package vars in `apiinstanceseed.go`: `seedMaxBytes = seeds.MaxBytes`, `planRestore = dbdoor.PlanRestore`, `restoreToTarget = dbdoor.RestoreToTarget`.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/console/ -run 'TestFrom' -count=1`
Expected: FAIL to compile (`fx.srv.cfg.SeedData undefined`, `seedMaxBytes undefined`).

- [ ] **Step 3: Write `apiinstanceseed.go`**

```go
package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// Seams for the tests.
var (
	seedMaxBytes    = seeds.MaxBytes
	planRestore     = dbdoor.PlanRestore
	restoreToTarget = dbdoor.RestoreToTarget
)

const seedRestoreDeadline = 30 * time.Minute

// seedFromReq is the create body's "from" (seeded-instances spec §4).
type seedFromReq struct {
	Host string `json:"host"`
	TXID uint64 `json:"txid,omitempty"`
}

// seedCreate is what handleAPIInstanceCreate has decided by the time it
// hands a seed door over: every ordinary check has passed.
type seedCreate struct {
	acct                  *Account
	app, principal, message string
	m                     *provision.Manifest
	rec                   provision.Record
	placed, regionFrom    string
}

// seedCommonRefusal is both seed doors' shape rule: an ordinary instance.
func seedCommonRefusal(kind string, addrs []string, role string, replicas []string) *doorRefusal {
	if (kind != "" && kind != "instance") || len(addrs) > 0 || role != "" || len(replicas) > 0 {
		return &doorRefusal{http.StatusBadRequest, "a seeded instance is an ordinary instance. Drop --kind, --addr and --role."}
	}
	return nil
}

// seedPlacementRefusal is both seed doors' placement rule.
func seedPlacementRefusal(c seedCreate) *doorRefusal {
	if c.placed != "" || c.m.Pool != "" {
		return &doorRefusal{http.StatusConflict, fmt.Sprintf("%s places its instances in a pool or on a fleet, so it cannot take a seeded instance.", c.app)}
	}
	return nil
}

// seedStoreRefusal is spec §4 Storage's existing-store rule for both doors.
func (s *Server) seedStoreRefusal(ctx context.Context, c seedCreate, seedID string) *doorRefusal {
	if !c.m.PrivateStorage {
		return nil
	}
	rec, _, err := objstore.GetIn(ctx, s.cfg.Releases, c.acct.Sqid, c.app, c.rec.Environment)
	if err != nil {
		log.Printf("console: seed store check %s/%s/%s: %v", c.acct.Sqid, c.app, c.rec.Environment, err)
		return &doorRefusal{http.StatusBadGateway, fmt.Sprintf("could not copy %s. Nothing was created. Try again.", c.rec.Host)}
	}
	if !seedOwnsStore(rec, seedID) {
		return &doorRefusal{http.StatusConflict, fmt.Sprintf("environment %s already has a store (%s). A seeded instance needs a new, empty one.", c.rec.Environment, storeBucketName(rec))}
	}
	return nil
}

func gib(n int64) string { return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30)) }

// createFrom is --from (spec §4).
func (s *Server) createFrom(w http.ResponseWriter, r *http.Request, c seedCreate, from seedFromReq) {
	ctx := r.Context()
	acct, app, host := c.acct, c.app, c.rec.Host
	source := strings.TrimSpace(from.Host)
	if ref := seedPlacementRefusal(c); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	if s.cfg.SeedData == nil || s.cfg.HibernateBucket == "" {
		jsonError(w, http.StatusServiceUnavailable, "this console has no data bucket set up, so it cannot create a seeded instance.")
		return
	}
	if ref := s.seedRegionReady(ctx, c.rec.Region, false); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	src, err := s.resolveDBSource(ctx, acct, c.principal, app, source)
	if ref := s.fromSourceRefusal(src, source, app, err); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	if src.rec.Region != c.rec.Region {
		jsonError(w, http.StatusConflict, "a copy stays in its source's region. To run it elsewhere, create it here and then run carlos move.")
		return
	}
	rd, err := s.dbReplica(ctx, src.prefix)
	if err != nil {
		log.Printf("console: from %s: replica client: %v", source, err)
		jsonError(w, http.StatusBadGateway, fmt.Sprintf("could not copy %s. Nothing was created. Try again.", source))
		return
	}
	client := dbdoor.NewClient(replicaDoer(rd))
	plan, err := planRestore(ctx, client, from.TXID)
	switch {
	case errors.Is(err, dbdoor.ErrHistoryGone):
		jsonError(w, http.StatusConflict, fmt.Sprintf("history before %d is no longer kept", from.TXID))
		return
	case errors.Is(err, dbdoor.ErrNothingReplicated):
		jsonError(w, http.StatusConflict, fmt.Sprintf("%s has not replicated anything yet. Wake it once, then try again.", source))
		return
	case err != nil:
		log.Printf("console: from %s: plan: %v", source, err)
		jsonError(w, http.StatusBadGateway, fmt.Sprintf("could not copy %s. Nothing was created. Try again.", source))
		return
	}
	if plan.RestoredBytes > seedMaxBytes {
		jsonError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("a copy of %s would be %s, over the 4 GiB limit.", source, gib(plan.RestoredBytes)))
		return
	}
	release_, ref := s.seedScratch.reserve(acct.Sqid+"/"+app, plan.RestoredBytes+plan.LTXBytes)
	if ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	defer release_()
	id, err := seeds.NewID()
	if err != nil {
		jsonError(w, http.StatusBadGateway, fmt.Sprintf("could not copy %s. Nothing was created. Try again.", source))
		return
	}
	if ref := s.seedStoreRefusal(ctx, c, id); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	rec := c.rec
	rec.Seed = &provision.SeedSource{ID: id, Kind: seeds.KindReplica, From: source, State: seeds.StateReserving,
		By: c.principal, At: time.Now().UTC()}
	if err := provision.CreateRecord(ctx, s.cfg.Releases, rec); err != nil {
		if errors.Is(err, release.ErrCASConflict) {
			jsonError(w, http.StatusConflict, "instance "+host+" already exists")
			return
		}
		log.Printf("console: from %s: reserve %s: %v", source, host, err)
		jsonError(w, http.StatusBadGateway, fmt.Sprintf("could not copy %s. Nothing was created. Try again.", source))
		return
	}
	// From here every failure leaves an aborted record for the box and the
	// console's finish to clean up (spec §4 step 7), written under a
	// context the client's departure cannot cancel.
	abort := func(why string) {
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), instanceStoreTimeout)
		defer cancel()
		if _, err := provision.SetRecordSeed(bg, s.cfg.Releases, acct.Sqid, app, host, provision.SeedAbort(id)); err != nil {
			log.Printf("console: from %s: abort %s after %s: %v", source, host, why, err)
		}
		s.bumpSerial(bg)
	}
	if c.m.PrivateStorage {
		if _, ok := s.instanceStoreProvisionFor(ctx, w, acct, app, rec.Environment, c.principal, id); !ok {
			abort("store provisioning")
			return
		}
	}
	dir, err := os.MkdirTemp(s.seedScratch.dir(), "from-")
	if err != nil {
		abort("scratch")
		jsonError(w, http.StatusInsufficientStorage, "the console has no room for this right now. Try again later.")
		return
	}
	defer os.RemoveAll(dir)
	rctx, cancel := context.WithTimeout(ctx, seedRestoreDeadline)
	defer cancel()
	grew := restoreWatch(rctx, cancel, dir, plan.RestoredBytes)
	restored, err := restoreToTarget(rctx, client, dir, plan.Target)
	if err != nil {
		abort("restore")
		switch {
		case grew():
			jsonError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the copy of %s grew past its planned size, so it was stopped and no instance was created.", source))
		case ctx.Err() != nil:
			// the client went away: nobody to answer
		case errors.Is(rctx.Err(), context.DeadlineExceeded):
			jsonError(w, http.StatusGatewayTimeout, fmt.Sprintf("copying %s took longer than 30 minutes, so no instance was created.", source))
		case errors.Is(err, dbdoor.ErrCheckFailed):
			jsonError(w, http.StatusUnprocessableEntity, fmt.Sprintf("the copy of %s failed its integrity check, so no instance was created.", source))
		case errors.Is(err, dbdoor.ErrHistoryGone):
			jsonError(w, http.StatusConflict, fmt.Sprintf("history before %d is no longer kept", from.TXID))
		default:
			log.Printf("console: from %s: restore: %v", source, err)
			jsonError(w, http.StatusBadGateway, fmt.Sprintf("could not copy %s. Nothing was created. Try again.", source))
		}
		return
	}
	sha, size, err := uploadSnapshot(ctx, s.cfg.SeedData, restored.Path, seeds.SnapshotKey(host, id))
	if err != nil {
		abort("upload")
		log.Printf("console: from %s: upload %s: %v", source, host, err)
		jsonError(w, http.StatusBadGateway, fmt.Sprintf("could not copy %s. Nothing was created. Try again.", source))
		return
	}
	published, err := provision.SetRecordSeed(ctx, s.cfg.Releases, acct.Sqid, app, host,
		provision.SeedPublishReplica(id, strconv.FormatUint(restored.TXID, 10), sha, size))
	if err != nil {
		abort("publish")
		log.Printf("console: from %s: publish %s: %v", source, host, err)
		jsonError(w, http.StatusBadGateway, fmt.Sprintf("could not copy %s. Nothing was created. Try again.", source))
		return
	}
	s.auditActivity(acct, app, c.principal, Activity{
		Action: "instance-seed", TargetType: "instance", Target: host, Message: c.message,
		Detail: fmt.Sprintf("seeded %s from %s at txid %d", host, source, restored.TXID),
	})
	s.bumpSerial(ctx)
	out := recordView(*published)
	out.RegionFrom = c.regionFrom
	writeJSON(w, http.StatusCreated, out)
}

// fromSourceRefusal maps resolveDBSource's answer to --from's sentences.
func (s *Server) fromSourceRefusal(src dbSource, source, app string, err error) *doorRefusal {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, os.ErrNotExist), errors.Is(err, ErrBadHost):
		return &doorRefusal{http.StatusConflict, fmt.Sprintf("no instance %s in %s. A copy can only come from an instance of the same app in the same account.", source, app)}
	case errors.Is(err, errSourceClass):
		return &doorRefusal{http.StatusConflict, fmt.Sprintf("%s is not an instance the platform keeps a replica of, so it cannot be copied.", source)}
	case errors.Is(err, ErrPooled):
		return &doorRefusal{http.StatusConflict, fmt.Sprintf("%s runs in the pool %s, so the platform keeps no replica of it to copy.", source, src.rec.Pool)}
	case errors.Is(err, ErrResidency):
		if fleet, ok := registry.FleetPlacement(src.rec.Region); ok {
			return &doorRefusal{http.StatusConflict, fmt.Sprintf("%s runs on your fleet %s, so the platform keeps no replica of it to copy.", source, fleet)}
		}
		return &doorRefusal{http.StatusConflict, s.dbResidencyRefusal(src.rec)}
	}
	log.Printf("console: from %s: resolve: %v", source, err)
	return &doorRefusal{http.StatusBadGateway, fmt.Sprintf("could not copy %s. Nothing was created. Try again.", source)}
}

// uploadSnapshot hashes path and writes it to key with one create-only
// PutFrom (spec §4 step 7.2; seekable and under the 5 GB single-PUT limit).
func uploadSnapshot(ctx context.Context, data release.Store, path, key string) (sha string, size int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	if size, err = io.Copy(h, f); err != nil {
		return "", 0, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", 0, err
	}
	if _, err := release.PutObjectFrom(ctx, data, key, f, size, ""); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), size, nil
}

// restoreWatch stats the restore's output every second and cancels the
// restore when it grows past limit (spec §4 step 5). grew reports whether
// it fired.
func restoreWatch(ctx context.Context, cancel context.CancelFunc, dir string, limit int64) (grew func() bool) {
	var fired atomicBool
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			matches, _ := filepath.Glob(filepath.Join(dir, "carlos-db-*", "replica.db"))
			for _, m := range matches {
				if st, err := os.Stat(m); err == nil && st.Size() > limit {
					fired.set()
					cancel()
					return
				}
			}
		}
	}()
	return fired.get
}
```

`atomicBool` is `struct{ v atomic.Bool }` with `set()` and `get() bool`; write it in the same file (import `sync/atomic`). `restoreWatch` ticks once a second, so `TestFromWatcherCancelsAnOvergrownRestore` needs a restore that runs for more than a second: if the fixture's 30-transaction restore finishes faster, wrap `restoreToTarget` in that test to sleep 1.5 s after it returns its result and check `grew` before using the result. Make `createFrom` check `grew()` after a successful restore too: a file over the reservation is refused (SD-N32) and aborted even if the watcher's tick came late.

`os.Open` here is a census site: add `internal/console/apiinstanceseed.go|uploadSnapshot|os.Open(path)` to `testdata/claim-authority-sites.txt` (the exact line the census test prints).

- [ ] **Step 4: Hand off from the create door**

In `handleAPIInstanceCreate`'s request struct, add:

```go
		// The seed doors (seeded-instances spec §4, §5.1): a create that
		// starts from a sibling's replica or an uploaded snapshot. Both run
		// every check above, then leave this handler (apiinstanceseed.go,
		// apiinstanceimport.go).
		From *seedFromReq `json:"from,omitempty"`
```

Right after `readJSON`/`checkedActivityMessage`:

```go
	seeded := req.From != nil
	if seeded {
		if ref := seedCommonRefusal(strings.TrimSpace(req.Kind), req.Addrs, strings.TrimSpace(req.Role), req.Replicas); ref != nil {
			jsonError(w, ref.Status, ref.Msg)
			return
		}
	}
```

Before `if m.PrivateStorage {` (`:1096`):

```go
	if seeded && m.PrivateStorage && strings.TrimSpace(req.Environment) != "" {
		s.refuseSeededEnvironment(w)
		return
	}
```

with `refuseSeededEnvironment` in `apiinstanceseed.go` (the sentence lives there, not in the legacy-exempt file):

```go
func (s *Server) refuseSeededEnvironment(w http.ResponseWriter) {
	jsonError(w, http.StatusConflict, "a seeded instance gets its own environment and an empty store")
}
```

After the `leftoverReplicaRefusal` block (`:1169`), before `cancel()`:

```go
	if req.From != nil {
		s.createFrom(w, r, seedCreate{acct: acct, app: app, principal: principal, message: message, m: m,
			rec: rec, placed: placed, regionFrom: regionFrom}, *req.From)
		return
	}
```

`apiinstances.go` gains no sentence: the moves gate's legacy exemption stays honest.

- [ ] **Step 5: Configure it**

`server.go` `Config`: `SeedData release.Store // the home region's data bucket, where seeds/ lives; nil: the seed doors answer 503`. `cmd/console/main.go`, in the `console.Config` literal: `SeedScratchDir: filepath.Join(filepath.Dir(envOr("CONSOLE_DB", "/data/console/console.db")), "scratch", "seeds"),` and, before the literal:

```go
	var seedData release.Store
	if dbBucket != "" {
		if sd, err := release.NewS3StoreIn(context.Background(), dbBucket, dbRegion); err != nil {
			log.Printf("console: seed data store: %v (the seed doors will answer 503)", err)
		} else {
			seedData = sd
		}
	}
```

and `SeedData: seedData,` in the literal. Add `"NewS3StoreIn": true` to `claimAuthoritySites`' `selected` set and the line `../../cmd/console/main.go|main|release.NewS3StoreIn(context.Background(), dbBucket, dbRegion)` to `testdata/claim-authority-sites.txt` (use the exact line the failing census test prints; the function name is the enclosing function's).

- [ ] **Step 6: Run the tests to verify they pass**

Run: `go test ./internal/console/ -run 'TestFrom|TestCreate|TestAPIInstanceCreate|TestClaimAuthoritySourceCensus' -count=1 && go test . -run 'TestMoves' -count=1`
Expected: PASS.

- [ ] **Step 7: Wire SD-N20 to SD-N26, SD-N30 to SD-N39, SD-N41 and commit**

Append those ids; run `go test . -run TestSeededWiredCopyIsApplied -count=1`.

```bash
git add internal/console/ cmd/console/main.go approved_seeded_copy_test.go
git commit -m "console: carlos instances create --from, reserve, restore, upload, publish (Plan 5 Task 5)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

### Task 6: `--from` and `--at` in the CLI, the SEED column, the docs

**Files:**
- Modify: `instances_cli.go:288` (`runInstancesCreate`), `:420` (`runInstancesList`)
- Modify: `apimode.go:3118` (`apiInstanceRecord`), `:3257` (add `instanceCreateFrom`)
- Create: `instances_seed.go` (`seedCell`, `apiSeed`), `instances_seed_test.go`
- Modify: `docs/site/cli.md` (under `### carlos instances`, `:612`)

**Interfaces:**
- Produces: `type apiSeed struct{ ID, Kind, From, TXID, SHA256, State, Reason string; Bytes int64 }` (json tags as the record's); `apiInstanceRecord.Seed *apiSeed` (`json:"seed,omitempty"`); `(s *apiSession) instanceCreateFrom(ctx, a apiAcct, app, host, region, channel, environment, from string, at uint64, messages ...string) (apiInstanceRecord, error)`; `seedCell(r apiInstanceRecord) string`.

`seedCell` renders spec §7's provenance: `-` for no seed; `reserving` SD-N46; replica `ready`/`placed` SD-N43; import `awaiting-upload` SD-N84, `uploaded` SD-N85, `ready` SD-N85 (the box has not swapped yet), `swapped`/`placed` SD-N86, `committed` SD-N83, `refused` SD-N87; `aborted`/`rolled-back` SD-N88. The import strings are wired here for the list's sake and their rows are wired by this task.

- [ ] **Step 1: Write the failing tests**

`instances_seed_test.go`:

```go
package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSeedCell(t *testing.T) {
	for _, c := range []struct {
		seed *apiSeed
		want string
	}{
		{nil, "-"},
		{&apiSeed{Kind: "replica", State: "reserving", From: "acme.go.tito.io"}, "copying from acme.go.tito.io"},
		{&apiSeed{Kind: "replica", State: "placed", From: "acme.go.tito.io", TXID: "4211"}, "seeded from acme.go.tito.io at txid 4211"},
		{&apiSeed{Kind: "import", State: "awaiting-upload"}, "import awaiting upload"},
		{&apiSeed{Kind: "import", State: "uploaded"}, "awaiting stop"},
		{&apiSeed{Kind: "import", State: "swapped"}, "swapped, awaiting verify"},
		{&apiSeed{Kind: "import", State: "committed", SHA256: "0123456789abcdef0123"}, "imported 0123456789ab"},
		{&apiSeed{Kind: "import", State: "refused", Reason: "the route belongs to app kass"}, "refused: the route belongs to app kass"},
		{&apiSeed{Kind: "import", State: "aborted"}, "aborting"},
	} {
		if got := seedCell(apiInstanceRecord{Seed: c.seed}); got != c.want {
			t.Errorf("seedCell(%+v) = %q, want %q", c.seed, got, c.want)
		}
	}
}

func TestInstanceCreateFromSendsTheSource(t *testing.T) {
	var body map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"host":"canary.go.tito.io","channel":"stable","seed":{"id":"sd_x","kind":"replica","from":"acme.go.tito.io","txid":"4211","state":"ready"}}`))
	}))
	defer ts.Close()
	rec, err := newTestSession(ts.URL).instanceCreateFrom(context.Background(), apiAcct{Seg: "bab"}, "titogo",
		"canary.go.tito.io", "", "", "", "acme.go.tito.io", 4200)
	if err != nil {
		t.Fatal(err)
	}
	from, _ := body["from"].(map[string]any)
	if from["host"] != "acme.go.tito.io" || from["txid"] != float64(4200) || body["host"] != "canary.go.tito.io" {
		t.Fatalf("body = %v", body)
	}
	if rec.Seed == nil || rec.Seed.TXID != "4211" {
		t.Fatalf("record = %+v", rec)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test . -run 'TestSeedCell|TestInstanceCreateFrom' -count=1`
Expected: FAIL to compile.

- [ ] **Step 3: Write `instances_seed.go` and the client call**

```go
package main

import "fmt"

// apiSeed is the record's seed as the CLI renders it
// (provision.SeedSource's wire shape).
type apiSeed struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	From   string `json:"from,omitempty"`
	TXID   string `json:"txid,omitempty"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

// seedCell is the list's SEED column (seeded-instances spec §7).
func seedCell(r apiInstanceRecord) string {
	s := r.Seed
	if s == nil {
		return "-"
	}
	switch s.State {
	case "reserving":
		return fmt.Sprintf("copying from %s", s.From)
	case "aborted", "rolled-back":
		return "aborting"
	case "refused":
		return fmt.Sprintf("refused: %s", s.Reason)
	}
	if s.Kind != "import" {
		return fmt.Sprintf("seeded from %s at txid %s", s.From, s.TXID)
	}
	switch s.State {
	case "awaiting-upload":
		return "import awaiting upload"
	case "uploaded", "ready":
		return "awaiting stop"
	case "swapped", "placed":
		return "swapped, awaiting verify"
	}
	sha := s.SHA256
	if len(sha) > 12 {
		sha = sha[:12]
	}
	return fmt.Sprintf("imported %s", sha)
}
```

`ready` for an import means the app has said it is stopped and the box has not swapped yet; SD-N85 ("awaiting stop") is the closest approved text, and the review can split it.

In `apimode.go`, `apiInstanceRecord` gains `Seed *apiSeed `json:"seed,omitempty"`` (comment: "the record's seed (seeded-instances spec §3.2); nil on an unseeded record and on an older console"), and:

```go
// instanceCreateFrom is `carlos instances create --from` (seeded-instances
// spec §4): the ordinary create body plus "from". The console answers when
// the copy is uploaded and published, which can take minutes, so the
// request uses its own client with no absolute timeout beyond the door's
// own 30-minute deadline.
func (s *apiSession) instanceCreateFrom(ctx context.Context, a apiAcct, app, host, region, channel, environment, from string, at uint64, messages ...string) (apiInstanceRecord, error) {
	in := struct {
		Host        string `json:"host"`
		Region      string `json:"region,omitempty"`
		Channel     string `json:"channel,omitempty"`
		Environment string `json:"environment,omitempty"`
		Message     string `json:"message,omitempty"`
		From        struct {
			Host string `json:"host"`
			TXID uint64 `json:"txid,omitempty"`
		} `json:"from"`
	}{Host: host, Region: region, Channel: channel, Environment: environment, Message: firstMutationMessage(messages)}
	in.From.Host, in.From.TXID = from, at
	body, _ := json.Marshal(in)
	ctx, cancel := context.WithTimeout(ctx, 35*time.Minute)
	defer cancel()
	res, err := s.c.doStream(ctx, http.MethodPost, apiPath(a, app, "/instances"), bytes.NewReader(body), int64(len(body)), http.Header{"Content-Type": {"application/json"}})
	if err != nil {
		return apiInstanceRecord{}, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusCreated {
		return apiInstanceRecord{}, apiErrorFromBody(res.StatusCode, raw)
	}
	var out apiInstanceRecord
	if err := json.Unmarshal(raw, &out); err != nil {
		return apiInstanceRecord{}, fmt.Errorf("instances create: unreadable response: %w", err)
	}
	return out, nil
}
```

`doStream` builds its own `http.Client{Timeout: shipHTTPClientTimeout}` (`auth.go:564`), whose zero value means no timeout; the 35-minute context bounds it.

- [ ] **Step 4: The flags, the output and the column**

In `runInstancesCreate`, after `replicas`:

```go
	from := fs.String("from", "", "copy this instance's database into the new one. The source must be an instance of the same app, in this console's region")
	at := fs.Int64("at", 0, "with --from, the transaction id to copy at (default: the latest)")
```

After `message, merr := …`:

```go
	if *from != "" || set["at"] {
		if *at < 0 || (set["at"] && *at == 0) || (*from == "" && set["at"]) {
			log.Fatalf("instances create: %s", "at must be a transaction id, a whole number above 0")
		}
		fmt.Fprintln(stdout, fmt.Sprintf("copying %s into %s. A large database can take several minutes.", *from, strings.TrimSpace(*host)))
		rec, err := sess.instanceCreateFrom(context.Background(), acct, app2, strings.TrimSpace(*host), strings.TrimSpace(*region),
			strings.TrimSpace(*channel), strings.TrimSpace(*environment), strings.TrimSpace(*from), uint64(*at), message)
		if err != nil {
			log.Fatalf("instances create: %v", err)
		}
		fmt.Fprintf(stdout, "%s %s\n", colorFor(stdout).ok("created instance"), instanceCreatedLine(rec, environmentSuffix(rec.Environment)))
		if rec.Seed != nil {
			mutedf(stdout, "  %s\n", seedCell(rec))
		}
		mutedf(stdout, "  the host comes live on the next reconcile pass on its box")
		return
	}
```

`--kind`, `--addr`, `--role` and `--replicas` with `--from` are refused by the console (SD-N36): `instanceCreateFrom` sends none of them, so a caller who combines them is told by the CLI before anything is sent. Add before the block: `if *from != "" && (*kind != "" || set["addr"] || *role != "" || *replicas != "") { log.Fatalf("instances create: %s", "a seeded instance is an ordinary instance. Drop --kind, --addr and --role.") }`.

In `runInstancesList`, the header becomes `fmt.Fprintln(w, "HOST\tREGION\tCHANNEL\tPOOL\tVERSION\tHEALTH\tUPSTREAMS\tDB\tCREATED\tBY\t"+"SEED")` (SD-N114 as its own literal, so the gate can find it), and each row's `Fprintf` gains one more `\t%s` with `seedCell(r)`.

In `docs/site/cli.md`, under `### carlos instances`, after the create examples (`:634`), add a paragraph with SD-N47's approved text and the example:

````markdown
```
carlos instances create --app titogo --host canary.go.tito.io --from acme.go.tito.io
carlos instances create --app titogo --host canary.go.tito.io --from acme.go.tito.io --at 4211
```
````

- [ ] **Step 5: Run the tests to verify they pass**

Run: `go test . -run 'TestSeedCell|TestInstanceCreateFrom|TestInstances|TestSeeded' -count=1`
Expected: PASS.

- [ ] **Step 6: Wire SD-N40, SD-N42 to SD-N47, SD-N83 to SD-N88, SD-N114 and commit**

Append those ids to `seededWiredIDs`. SD-N40 is the CLI's alone (the wire's `uint64` cannot carry a negative, and 0 means latest), and its deck row names `instances_cli.go`. Run `go test . -run TestSeededWiredCopyIsApplied -count=1`.

```bash
git add instances_cli.go instances_seed.go instances_seed_test.go apimode.go docs/site/cli.md approved_seeded_copy_test.go
git commit -m "carlos instances create --from and --at, and the SEED column (Plan 5 Task 6)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

### Task 7: Plan gate

- [ ] **Step 1: Cross-compile and run the touched packages under -race**

Run:
```bash
GOOS=darwin go build ./... && GOOS=windows go build ./... && GOOS=linux GOARCH=arm64 go build ./... && \
nice go test -race ./internal/dbdoor/ ./internal/objstore/ ./internal/console/ . -count=1
```
Expected: builds clean; tests PASS, including `TestClaimAuthoritySourceCensus` and the moves copy gate.

---

## Self-review

- Spec coverage: §4's gate (Task 5 through `cliRoute`'s instance role; Task 1 leaves `dbGate` person-only), `resolveDBSource` (Task 1), steps 1 to 7 (Task 5), step 4's TXID target and the history refusal (Task 2), step 5's exact size, 413, the pool, 507, the limits, 429, the deadline and the watcher (Tasks 2, 3, 5), step 6's private 0700 scratch and `CheckDBContext` through `RestoreToTarget` (Task 5), step 7's reserve, upload with `PutFrom`, publish, and abort on failure (Task 5), "Cleanup" on every path and at start (Tasks 3, 5), "Environment" and "Storage" (Tasks 4, 5), §7's list cell and audit row (Tasks 5, 6).
- §3.1 residency: the target region must equal the source's, and `resolveDBSource` refuses a source outside this console's region with the existing sentence.
- Deviation: the seed `ID` is recorded on the store record's `Declared` block, not its `GrantBlock` (Task 4's note). The guarantee is the same: only that seed may reuse or tear down the store.
- Deviation: `--from` keeps the HTTP request open until the copy is published (up to the 30-minute deadline); the spec does not say whether the door is synchronous.
- Deviation: an `--at` at or past the latest transaction copies the latest (Task 2's `RestorePlan.Target`); the spec names only the too-old case.
