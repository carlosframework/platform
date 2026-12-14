package ops

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/replicagen"

	"github.com/aws/smithy-go"
	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/lease"
)

// Only proven damage is failed (Fable P2-5, re-review item 4): the
// restored copy's check proved it damaged (lease.ErrCheckFailed), or the
// replica's LTX failed its checksum or was not an LTX file, with no
// storage or transport error behind it. Everything else is unverified,
// storage_unavailable, because it says nothing certain about the copy and
// a failed verdict pages as an incident: a body cut short, a network or
// API error, a full disk, a check that could not open the copy, and any
// error the drill does not recognise.
func TestVerifyHibernatingOnlyDamageFails(t *testing.T) {
	s3err := &smithy.OperationError{ServiceID: "S3", OperationName: "GetObject",
		Err: &smithy.GenericAPIError{Code: "SlowDown", Message: "reduce your request rate"}}
	reset := &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	// A real SQLite open failure, from the check lease runs on the copy.
	openErr := lease.CheckDB(t.TempDir())
	if openErr == nil || errors.Is(openErr, lease.ErrCheckFailed) {
		t.Fatalf("fixture: CheckDB on a directory = %v, want an unmarked open error", openErr)
	}
	for name, c := range map[string]struct {
		err    error
		result string
		reason string
	}{
		"check proved damage": {fmt.Errorf("%w: integrity_check: page 4 corrupt", lease.ErrCheckFailed),
			dbverify.ResultFailed, ReasonRestoreError},
		"ltx checksum mismatch": {fmt.Errorf("restore: decode database: decode page 3: %w", ltx.ErrChecksumMismatch),
			dbverify.ResultFailed, ReasonRestoreError},
		"not an ltx file": {fmt.Errorf("restore: decode database: decode header: unmarshal header: %w", ltx.ErrInvalidFile),
			dbverify.ResultFailed, ReasonRestoreError},
		"ltx corrupted": {fmt.Errorf("restore: %w", litestream.ErrLTXCorrupted),
			dbverify.ResultFailed, ReasonRestoreError},
		"checksum mismatch over a reset connection": {
			fmt.Errorf("restore: decode database: %w (the replica's last read error: %w)", ltx.ErrChecksumMismatch, reset),
			dbverify.ResultUnverified, ReasonStorageUnavailable},
		"body cut short": {fmt.Errorf("restore: decode database: decode page 3: %w", io.ErrUnexpectedEOF),
			dbverify.ResultUnverified, ReasonStorageUnavailable},
		"sqlite open failure": {openErr, dbverify.ResultUnverified, ReasonStorageUnavailable},
		"unknown error": {errors.New("restore: decode database: unexpected pgno while decoding page: read 7, expected 6"),
			dbverify.ResultUnverified, ReasonStorageUnavailable},
		"storage refused": {fmt.Errorf("restore: cannot calc restore plan: %w", s3err),
			dbverify.ResultUnverified, ReasonStorageUnavailable},
		"connection reset": {fmt.Errorf("restore: decode database: decode header: EOF (the replica's last read error: %w)", reset),
			dbverify.ResultUnverified, ReasonStorageUnavailable},
		"disk full": {fmt.Errorf("restore: decode database: write page 9: %w",
			&fs.PathError{Op: "write", Path: "/var/cache/carlos-verify/x/verify.db.tmp", Err: syscall.ENOSPC}),
			dbverify.ResultUnverified, ReasonStorageUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newDrillFx(t, "a.example.com")
			fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) { return 0, c.err })
			v := fx.run(context.Background(), fx.drill(), fx.routes("a.example.com"), nil)["a.example.com"]
			if v.Result != c.result || v.Reason != c.reason {
				t.Fatalf("verdict %s/%s, want %s/%s (%+v)", v.Result, v.Reason, c.result, c.reason, v)
			}
			if v.Detail == "" {
				t.Fatal("the verdict does not carry the error")
			}
			fx.scratchEmpty()
		})
	}
	// A listing or planning error is the storage's, never the copy's.
	t.Run("planning", func(t *testing.T) {
		fx := newDrillFx(t, "a.example.com")
		swap(t, &openReplica, func(context.Context, string, string, string) (dbdoor.ReplicaReader, error) {
			return nil, fmt.Errorf("list: %w", s3err)
		})
		v := fx.run(context.Background(), fx.drill(), fx.routes("a.example.com"), nil)["a.example.com"]
		if !v.Unverified() || v.Reason != ReasonStorageUnavailable {
			t.Fatalf("verdict %+v, want unverified/storage_unavailable", v)
		}
	})
}

// missingClient is a file replica client whose LTX objects answer
// os.ErrNotExist (what the S3 client returns for a missing key) while gone
// says so: an object a listing named that compaction has since removed.
type missingClient struct {
	*lsfile.ReplicaClient
	mu    sync.Mutex
	gone  func(level int, minTXID, maxTXID ltx.TXID, n int) bool
	opens int
}

func (c *missingClient) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	c.mu.Lock()
	c.opens++
	gone := c.gone(level, minTXID, maxTXID, c.opens)
	c.mu.Unlock()
	if gone {
		return nil, os.ErrNotExist
	}
	return c.ReplicaClient.OpenLTXFile(ctx, level, minTXID, maxTXID, offset, size)
}

// A planned object that disappears before its header or contents are read
// goes through the same bounded replan as an unreachable transaction
// (Astra P2-3), through the real planner (dbdoor.PlanListed) and the real
// downloader and restore (lease.VerifyReaderAt): a replan that finds the
// history whole passes, and history still missing on the second plan is
// unverified, plan_moved, never a failure.
func TestVerifyHibernatingReplansAMissingObject(t *testing.T) {
	const host = "a.example.com"
	for name, c := range map[string]struct {
		// gone decides, per open, whether the object is missing. The
		// replica's files are 1-1, 2-2 and 3-3; the planner reads only the
		// last one's header, the restore reads all three.
		gone   func(level int, minTXID, maxTXID ltx.TXID, n int) bool
		result string
		reason string
	}{
		"header gone once": {func(_ int, _, max ltx.TXID, n int) bool { return max == 3 && n == 1 },
			dbverify.ResultPassed, ""},
		"contents gone once": {func(_ int, min, _ ltx.TXID, n int) bool { return min == 1 && n <= 2 },
			dbverify.ResultPassed, ""},
		"header gone for good": {func(_ int, _, max ltx.TXID, _ int) bool { return max == 3 },
			dbverify.ResultUnverified, ReasonPlanMoved},
		"contents gone for good": {func(_ int, min, _ ltx.TXID, _ int) bool { return min == 1 },
			dbverify.ResultUnverified, ReasonPlanMoved},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newDrillFx(t, host)
			client := &missingClient{ReplicaClient: lsfile.NewReplicaClient(fx.replica), gone: c.gone}
			opens, plans := 0, 0
			swap(t, &openReplica, func(context.Context, string, string, string) (dbdoor.ReplicaReader, error) {
				opens++
				return planCounter{ReplicaReader: client, plans: &plans}, nil
			})
			swap(t, &verifyAt, lease.VerifyReaderAt) // the production restore, over the planner's listing
			v := fx.run(context.Background(), fx.drill(), fx.routes(host), nil)[host]
			if v.Result != c.result || v.Reason != c.reason {
				t.Fatalf("verdict %s/%s, want %s/%s (%+v)", v.Result, v.Reason, c.result, c.reason, v)
			}
			if plans != 2 || opens != 1 {
				t.Fatalf("planned %d times over %d resolutions, want once and one replan over one (G4)", plans, opens)
			}
			fx.scratchEmpty()
		})
	}
}

// planCounter counts plans: each plan lists the snapshot level of the
// replica once (dbdoor.PlanListed's listing keeps what it listed).
type planCounter struct {
	dbdoor.ReplicaReader
	plans *int
}

func (c planCounter) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	if level == litestream.SnapshotLevel {
		*c.plans++
	}
	return c.ReplicaReader.LTXFiles(ctx, level, seek, useMetadata)
}

// corruptReplica writes a one-file replica in dir: an LTX snapshot (TXID
// 1) of a small database whose page 3 is scribbled over. The LTX itself is
// whole and checksummed, so the restore succeeds, and only the check of
// the restored copy finds the damage: integrity_check's answer is not ok.
func corruptReplica(t *testing.T, dir string) {
	replicaWithEdit(t, dir, func(raw []byte) {
		for i := 2*4096 + 100; i < 2*4096+612; i++ {
			raw[i] = 0xA5
		}
	})
}

func replicaWithEdit(t *testing.T, dir string, edit func([]byte)) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "corrupt.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"PRAGMA journal_mode=DELETE", "CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT)"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 100; i++ {
		if _, err := db.Exec("INSERT INTO t (body) VALUES (?)", "row padding to force several pages"); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const pageSize = 4096
	edit(raw)
	var buf bytes.Buffer
	enc, err := ltx.NewEncoder(&buf)
	if err != nil {
		t.Fatal(err)
	}
	commit := uint32(len(raw) / pageSize)
	if err := enc.EncodeHeader(ltx.Header{Version: ltx.Version, Flags: ltx.HeaderFlagNoChecksum, PageSize: pageSize,
		Commit: commit, MinTXID: 1, MaxTXID: 1, Timestamp: 1000}); err != nil {
		t.Fatal(err)
	}
	for pgno := uint32(1); pgno <= commit; pgno++ {
		if err := enc.EncodePage(ltx.PageHeader{Pgno: pgno}, raw[(pgno-1)*pageSize:pgno*pageSize]); err != nil {
			t.Fatal(err)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	out := lsfile.NewReplicaClient(dir).LTXFilePath(0, 1, 1)
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A real damaged database, through the real planner, downloader, restore
// and check: failed, restore_error, the check's own words in the detail.
func TestVerifyHibernatingRealCorruptionFails(t *testing.T) {
	const host = "a.example.com"
	fx := newDrillFx(t, host)
	replica := t.TempDir()
	corruptReplica(t, replica)
	client := lsfile.NewReplicaClient(replica)
	swap(t, &openReplica, func(context.Context, string, string, string) (dbdoor.ReplicaReader, error) {
		return client, nil
	})
	swap(t, &verifyAt, lease.VerifyReaderAt) // the production restore, over the planner's listing
	v := fx.run(context.Background(), fx.drill(), fx.routes(host), nil)[host]
	if v.Result != dbverify.ResultFailed || v.Reason != ReasonRestoreError || !strings.Contains(v.Detail, "integrity_check") {
		t.Fatalf("verdict %+v, want failed/restore_error from integrity_check", v)
	}
	fx.scratchEmpty()
}

// countingReader counts every listing of each level, per prefix, that a
// drill makes through the reader openReplica hands it. Its dynamic type is
// a full file replica client, which could write: the drill must not reach
// that.
type countingReader struct {
	*lsfile.ReplicaClient
	mu     *sync.Mutex
	lists  map[string]map[int]int
	prefix string
	t      *testing.T
}

func (c *countingReader) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	c.mu.Lock()
	if c.lists[c.prefix] == nil {
		c.lists[c.prefix] = map[int]int{}
	}
	c.lists[c.prefix][level]++
	c.mu.Unlock()
	return c.ReplicaClient.LTXFiles(ctx, level, seek, useMetadata)
}

func (c *countingReader) WriteLTXFile(context.Context, int, ltx.TXID, ltx.TXID, io.Reader) (*ltx.FileInfo, error) {
	c.t.Error("the drill wrote an LTX file")
	return nil, errors.New("trap")
}

func (c *countingReader) DeleteLTXFiles(context.Context, []*ltx.FileInfo) error {
	c.t.Error("the drill deleted LTX files")
	return errors.New("trap")
}

func (c *countingReader) DeleteAll(context.Context) error {
	c.t.Error("the drill deleted a replica")
	return errors.New("trap")
}

// The production restore (verifyAt as shipped) reads through the planner's
// own listing (member backups 2a, R2): each level of each host is listed
// once per run, by the plan, and never again by the restore (10 LISTs a
// host, not 20), and nothing the drill holds can write the replica.
func TestVerifyHibernatingListsEachLevelOncePerHost(t *testing.T) {
	hosts := []string{"a.example.com", "b.example.com"}
	fx := newDrillFx(t, hosts...)
	swap(t, &verifyAt, lease.VerifyReaderAt) // the production restore, not the fixture's stub
	var mu sync.Mutex
	lists := map[string]map[int]int{}
	swap(t, &openReplica, func(_ context.Context, _, prefix, _ string) (dbdoor.ReplicaReader, error) {
		return &countingReader{ReplicaClient: lsfile.NewReplicaClient(fx.replica), mu: &mu, lists: lists, prefix: prefix, t: t}, nil
	})
	got := fx.run(context.Background(), fx.drill(), fx.routes(hosts...), nil)
	for _, h := range hosts {
		if v := got[h]; !v.OK() {
			t.Fatalf("%s: verdict %+v, want passed", h, v)
		}
		levels := lists[fx.prefix(h)]
		for level := 0; level <= litestream.SnapshotLevel; level++ {
			if n := levels[level]; n != 1 {
				t.Errorf("%s: level %d listed %d times, want once", h, level, n)
			}
		}
		if len(levels) != litestream.SnapshotLevel+1 {
			t.Errorf("%s: listed levels %v, want 0 to %d", h, levels, litestream.SnapshotLevel)
		}
	}
	fx.scratchEmpty()
}

// SQLite accepts this reserved header byte. It disqualifies counter
// evidence alone. Nothing about the restore or alert streak changes.
func TestDrillCounterUnavailableAfterCleanRestore(t *testing.T) {
	const host = "a.example.com"
	fx := newRunFx(t, host)
	fx.holdLease(host)
	writeCounterDB(t, filepath.Join(fx.dataDir, host+".db"), 3)
	dir := t.TempDir()
	replicaWithEdit(t, dir, func(raw []byte) { raw[72] = 1 })
	fx.replicaFor[fx.prefix(host)] = dir
	swap(t, &verifyAt, verifyDrillAt)
	for i := 0; i < 3; i++ {
		fx.clock.Advance(24 * time.Hour)
		fx.writeSelf(fxSelf, false)
		if code := fx.runner().run(context.Background()); code != 0 {
			t.Fatalf("night %d: exit %d: %s", i, code, fx.logs)
		}
		local, err := fx.localCopy()
		if err != nil {
			t.Fatal(err)
		}
		for _, record := range []*dbverify.Record{local, fx.published(fxSelf)} {
			v := record.Hosts[host]
			if !v.OK() || v.Freshness != dbverify.FreshnessUnknown || v.UnverifiedRuns != 0 || v.TXID != 1 || fx.localReads.Load() != int32(i+1) {
				t.Fatalf("night %d: %+v, %d live comparisons", i, v, fx.localReads.Load())
			}
		}
	}
}

// The paths used by offline landing and generation verification keep
// their pre-drill contract, including the original counter.
func TestMoveAndGenerationAcceptCleanRestoreWithoutDrillCounter(t *testing.T) {
	fx := newRSFixture(t)
	dir := t.TempDir()
	replicaWithEdit(t, dir, func(raw []byte) { raw[72] = 1 })
	gen := replicagen.Name(42)
	for _, g := range []string{replicagen.Root, gen} {
		if _, err := fx.m.PutFileReplica(rsBucket, replicagen.Prefix(rsLoc, g), dir); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if n, err := lease.VerifyReplica(ctx, rsBucket, rsLoc, "us-east-1", t.TempDir()); err != nil || n == 0 {
		t.Fatalf("offline landing: counter %d, %v", n, err)
	}
	if tx, err := lease.VerifyGeneration(ctx, rsBucket, rsLoc, "us-east-1", gen, t.TempDir()); err != nil || tx != 1 {
		t.Fatalf("generation: txid %d, %v", tx, err)
	}
}

// Lack of a restored counter must never hide an independently missing
// expected source. The lease guard still decides whether absence counts.
func TestDrillsMissingSourceWithoutCounter(t *testing.T) {
	const host = "missing.example.com"
	t.Run("box", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "missing.db")
		cfg := filepath.Join(dir, "litestream.yml")
		if err := os.WriteFile(cfg, []byte(LitestreamConfig([]string{path}, "b", "p", "eu-west-1")), 0600); err != nil {
			t.Fatal(err)
		}
		swap(t, &restoreAndCheckFn, func(_, _, src, tmp string) error {
			dst := filepath.Join(tmp, filepath.Base(src))
			writeCounterDB(t, dst, 1)
			raw, err := os.ReadFile(dst)
			if err != nil {
				return err
			}
			raw[72] = 1
			if err = os.WriteFile(dst, raw, 0600); err != nil {
				return err
			}
			return CheckRestoredDB(dst)
		})
		var err error
		tmp := t.TempDir()
		out := captureStdout(t, func() { err = RestoreVerify("litestream", cfg, tmp) })
		if err == nil || !strings.Contains(out, "source database is not on disk") {
			t.Fatalf("missing source hidden: %v, %s", err, out)
		}
	})
	t.Run("agent", func(t *testing.T) {
		fx := newRunFx(t, host)
		dir := t.TempDir()
		replicaWithEdit(t, dir, func(raw []byte) { raw[72] = 1 })
		fx.replicaFor[fx.prefix(host)] = dir
		swap(t, &verifyAt, verifyDrillAt)
		fx.writeSelf(fxSelf, false)
		if code := fx.runner().run(t.Context()); code != 0 || fx.localReads.Load() != 0 {
			t.Fatal("absence counted without lease")
		}
		fx.holdLease(host)
		code := fx.runner().run(t.Context())
		v := fx.published(fxSelf).Hosts[host]
		if code == 0 || v.Result != dbverify.ResultFailed || v.Reason != ReasonStale || !strings.Contains(v.Detail, "source database is not on disk") {
			t.Fatalf("missing source hidden: exit %d, %+v", code, v)
		}
	})
}
