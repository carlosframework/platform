package lease

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// restoreForVerify is the verify restore behind a package var so the
// drill's three outcomes (clean, damaged, never-replicated) are testable
// without S3.
var restoreForVerify = func(ctx context.Context, out, bucket, prefix, region string, txid ltx.TXID) (bool, error) {
	client, err := verifyReplicaClient(ctx, bucket, prefix, region)
	if err != nil {
		return false, err
	}
	return restoreRecorded(ctx, client, out, txid)
}

// verifyReplicaClient is the replica client a verify restore reads, behind
// a package var so tests can hand it a litestream file replica and still
// run the real pinned restore, check and sweep. Resolved as Restore
// resolves its own (ResolveReplica): the generation head.json names, or
// the root when there is none.
var verifyReplicaClient = func(ctx context.Context, bucket, prefix, region string) (litestream.ReplicaClient, error) {
	r, err := ResolveReplica(ctx, bucket, prefix, region)
	if err != nil {
		return nil, err
	}
	return r.Client, nil
}

// restoreRecorded is restoreFrom for a verify restore, which must tell the
// replica's storage failing from the replica's bytes failing: a pinned
// restore (txid not zero) reads through a readRecorder, and a restore error
// carries the last error the replica gave an open or a read as well,
// wrapped, so errors.Is and errors.As reach it. Upstream ltx v0.5.1's
// Compactor dropped the error of an input whose header it could not read,
// so the restore failed as "decode header: EOF", the same words a
// truncated file gives; the pinned fork (third_party/ltx) now returns it,
// and the recorder still names the last read error beside the restore's
// own words. An unpinned restore is not wrapped: it may take
// litestream's v0.3 path, which needs the client's own type.
func restoreRecorded(ctx context.Context, client litestream.ReplicaClient, out string, txid ltx.TXID) (bool, error) {
	if txid == 0 {
		return restoreFrom(ctx, client, out, txid)
	}
	rec := &readRecorder{ReplicaClient: client}
	ok, err := restoreFrom(ctx, rec, out, txid)
	if err != nil {
		if last := rec.last(); last != nil && !errors.Is(err, last) {
			err = fmt.Errorf("%w (the replica's last read error: %w)", err, last)
		}
	}
	return ok, err
}

// readRecorder is a replica client that remembers the last error an open
// or a read of an LTX file returned (io.EOF is a read's normal end, not an
// error).
type readRecorder struct {
	litestream.ReplicaClient
	mu  sync.Mutex
	err error
}

func (r *readRecorder) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	rc, err := r.ReplicaClient.OpenLTXFile(ctx, level, minTXID, maxTXID, offset, size)
	if err != nil {
		r.note(err)
		return nil, err
	}
	return &recordedRead{ReadCloser: rc, r: r}, nil
}

func (r *readRecorder) note(err error) {
	r.mu.Lock()
	r.err = err
	r.mu.Unlock()
}

func (r *readRecorder) last() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

type recordedRead struct {
	io.ReadCloser
	r *readRecorder
}

func (rr *recordedRead) Read(p []byte) (int, error) {
	n, err := rr.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		rr.r.note(err)
	}
	return n, err
}

// restoreFrom restores client's replica into out through transaction txid,
// with litestream's own restore (RestoreOptions.TXID); zero is the newest
// copy. With txid zero, a replica that holds no recognised backup file is
// restored=false and a nil error, Restore's "boot fresh"; one that holds
// backup files but no chain a restore can start from is ErrNoRestorableBackup
// (nothingOrUnrestorable). A pinned txid the replica cannot reach is an
// error wrapping litestream.ErrTxNotAvailable instead: the caller planned
// that transaction from a listing, so its absence is something that
// changed, never "nothing replicated yet".
// pageSizeSwapGuidance is a restore's refusal over a replica that mixes
// two page sizes (#1786, #1787). Copy approved by a Luna pass.
const pageSizeSwapGuidance = "The replica contains files with two page sizes. The database file changed while no changes were replicated, so the restore was refused. Nothing was restored or overwritten, and no wrong data was returned. Do not delete replica files. Points before the swap still restore with `carlos db pull --at <time>`. Report this in discussion #1787."

// restoreFrom is described above. Before it writes anything it refuses a
// restore that would leave newer work out (checkListed), and then restores
// from the listing it judged.
func restoreFrom(ctx context.Context, client litestream.ReplicaClient, out string, txid ltx.TXID) (bool, error) {
	held, _, err := judged(ctx, client, txid, time.Time{})
	if err != nil {
		return false, err
	}
	return restoreHeld(ctx, held, client, out, txid)
}

// judged is client held to one listing of the replica, which a restore to
// txid or at was judged on (checkListed, AtMoment), also where it is refused. A replica that also holds
// litestream v0.3 files is not judged: which format a restore reads is
// litestream's choice, by their times.
func judged(ctx context.Context, client litestream.ReplicaClient, txid ltx.TXID, at time.Time) (held litestream.ReplicaClient, short bool, err error) {
	infos, err := listDated(ctx, client)
	if err != nil {
		return nil, false, fmt.Errorf("lease: list the replica to check a restore: %w", err)
	}
	held = listed(client, infos)
	if at.IsZero() {
		err = checkListed(ctx, client, infos, txid)
	} else {
		var m Moment
		if m, err = AtMoment(ctx, client, infos, at); err == nil {
			held, short = listed(client, m.Files), m.MayStopShort
		}
	}
	if err == nil || !errors.Is(err, ErrNoRestorableBackup) {
		return held, short, err
	}
	if txid == 0 {
		if v3, gerr := hasV3(ctx, client); gerr != nil {
			return nil, false, gerr
		} else if v3 {
			return held, false, nil
		}
	}
	return held, short, err
}

func hasV3(ctx context.Context, client litestream.ReplicaClient) (bool, error) {
	v3, ok := client.(litestream.ReplicaClientV3)
	if !ok {
		return false, nil
	}
	gens, err := v3.GenerationsV3(ctx)
	if err != nil {
		return false, fmt.Errorf("lease: list the replica's v0.3 files to check a restore: %w", err)
	}
	return len(gens) > 0, nil
}

// refuseNoPlan is restoreHeld's refusal of files that give no database, before
// anything is restored. It asks the store only when there is one.
func refuseNoPlan(ctx context.Context, held, client litestream.ReplicaClient) error {
	infos, err := listLTXInfos(ctx, held)
	if err != nil || len(infos) == 0 {
		return err
	}
	_, perr := planOver(ctx, infos)
	if perr == nil {
		return nil
	}
	if v3, err := hasV3(ctx, client); v3 || err != nil {
		return err
	}
	if plannerSaysGap(perr) {
		return confirmGap(ctx, client, perr)
	}
	return nothingOrUnrestorable(ctx, client, perr)
}

// restoreUnjudged is restoreFrom without the check: for a storage
// generation, where one owner numbers every file.
func restoreUnjudged(ctx context.Context, client litestream.ReplicaClient, out string, txid ltx.TXID) (bool, error) {
	return restoreHeld(ctx, client, client, out, txid)
}

// restoreHeld restores what held lists. "Nothing there" and a gap are then
// asked of client again, never of the listing that said so.
func restoreHeld(ctx context.Context, held, client litestream.ReplicaClient, out string, txid ltx.TXID) (bool, error) {
	// A nil *DB is litestream's own pattern for URL restores (the CLI does
	// the same): Restore only needs the replica client and the output path.
	r := litestream.NewReplicaWithClient(nil, held)
	opt := litestream.NewRestoreOptions()
	opt.OutputPath = out
	opt.TXID = txid
	if err := r.Restore(ctx, opt); err != nil {
		if txid == 0 && (errors.Is(err, litestream.ErrTxNotAvailable) || errors.Is(err, litestream.ErrNoSnapshots)) {
			return false, nothingOrUnrestorable(ctx, client, err)
		}
		if txid != 0 && errors.Is(err, litestream.ErrTxNotAvailable) {
			return false, fmt.Errorf("transaction %s is not restorable: %w", txid, err)
		}
		if errors.Is(err, ltx.ErrMismatchedPageSizes) {
			return false, fmt.Errorf("%s Details: %w", pageSizeSwapGuidance, err)
		}
		if txid == 0 && plannerSaysGap(err) {
			return false, confirmGap(ctx, client, err)
		}
		return false, err
	}
	return true, nil
}

// confirmGap is restoreFrom's answer when litestream's restore of the
// newest copy failed in words that name a gap in the chain (#2053, review
// round 5): ErrChainGap, an ErrNoRestorableBackup, only when the planner
// says so again over a listing of the replica fed through pinnedLTX. That
// client serves the listing and nothing else, with no storage behind it,
// so the words can only be litestream's planner's own, never a storage
// or transport error that happens to contain them. A listing that fails,
// or a plan that no longer finds the gap, leaves restoreErr as it was: an
// ordinary error.
func confirmGap(ctx context.Context, client ltxLister, restoreErr error) error {
	infos, err := listLTXInfos(ctx, client)
	if err != nil {
		return restoreErr
	}
	if _, perr := planOver(ctx, infos); !plannerSaysGap(perr) {
		return restoreErr
	}
	return fmt.Errorf("%w: %w", restoreErr, ErrChainGap)
}

// listLTXInfos lists every LTX file of every level client holds.
func listLTXInfos(ctx context.Context, client ltxLister) ([]ltx.FileInfo, error) {
	var infos []ltx.FileInfo
	for level := 0; level <= litestream.SnapshotLevel; level++ {
		itr, err := client.LTXFiles(ctx, level, 0, false)
		if err != nil {
			return nil, err
		}
		for itr.Next() {
			infos = append(infos, *itr.Item())
		}
		ierr := itr.Err()
		cerr := itr.Close()
		if ierr != nil {
			return nil, ierr
		}
		if cerr != nil {
			return nil, cerr
		}
	}
	return infos, nil
}

// nothingOrUnrestorable is restoreFrom's answer when litestream's restore
// of the newest copy found nothing to restore (restoreErr): nil, "boot
// fresh", only when the replica holds no recognised backup file, and
// ErrNoRestorableBackup when it holds backup files but no chain a restore
// can start from. A recognised backup file is one litestream lists: an
// LTX file named as litestream names them, at any level, or a v0.3
// snapshot or WAL segment. Other objects under the prefix are not backups
// and do not count: the lease's own lock.json is one, and so is a stray
// or misnamed file litestream's listing skips (review round 1, P3).
//
// litestream's error cannot tell the two apart. Its LTX restore answers
// ErrTxNotAvailable both for an empty replica and for one whose snapshot
// and first files are gone, because CalcRestorePlan finds no file
// starting at TXID 1 either way, and it never checks the files after them
// unless a chain started. So the replica is listed: any LTX file at any
// level means a backup exists. ErrNoSnapshots comes only from litestream's
// v0.3 restore, which it takes only when v0.3 snapshots or WAL segments
// exist (shouldUseV3Restore), so it always means files without a start.
// A listing that fails is that error: "we could not tell" is never
// "there was nothing there".
func nothingOrUnrestorable(ctx context.Context, client litestream.ReplicaClient, restoreErr error) error {
	if errors.Is(restoreErr, litestream.ErrNoSnapshots) {
		return fmt.Errorf("litestream v0.3 files without a snapshot: %w: %w", ErrNoChainStart, restoreErr)
	}
	has, err := hasReplicaIn(ctx, client)
	if err != nil {
		return fmt.Errorf("lease: the restore found nothing to start from, and listing the replica to tell an empty one from a broken one failed: %w", err)
	}
	if has {
		return fmt.Errorf("LTX files: %w: %w", ErrNoChainStart, restoreErr)
	}
	return nil
}

// ErrNoReplica reports that a prefix holds no backup at all — a brand-new
// instance that has never replicated, not a damaged one. Verification callers
// must keep the two apart: "nothing to restore yet" is not a failure, and
// reporting it as one would train operators to ignore the alarm.
var ErrNoReplica = errors.New("no replica in prefix")

// ErrNoRestorableBackup reports a replica that holds backup files but no
// chain a restore can start from: its snapshot, or the first files of its
// chain, are gone. It is never "nothing to restore". An instance whose
// replica answers it must stay stopped with the files kept, because booting
// it fresh would serve an empty database and then replicate that over the
// backup that is left.
var ErrNoRestorableBackup = errors.New("lease: the replica holds backup files, but none a restore can start from")

// CheckDB opens path read-only and proves it is a sane SQLite database:
// integrity_check == ok and at least one table present. It is the one check a
// disaster recovery leans on, so it lives here — beside Restore — where both
// the wake path (internal/activator) and the verification pass (internal/ops)
// can reach it without either importing the other.
//
// The schema check is not pedantry: a restore that yields a valid but empty
// database passes integrity_check and would be useless in the recovery it was
// meant for.
func CheckDB(path string) error {
	return CheckDBContext(context.Background(), path)
}

// CheckDBContext is CheckDB that stops when ctx does: the integrity scan
// reads every page, and a caller that has been asked to stop (carlos db,
// on Ctrl-C) should not finish a full scan first.
func CheckDBContext(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	// busy_timeout first, always (Global Constraints) — and on a garbage file
	// this first statement is what fails loudly instead of a later query.
	if _, err := db.ExecContext(ctx, "PRAGMA busy_timeout=5000"); err != nil {
		return fmt.Errorf("open: %w", err)
	}
	var res string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&res); err != nil {
		return damagedIf(sqliteSaysDamaged(err), fmt.Errorf("integrity_check: %w", err))
	}
	if res != "ok" {
		return checkError{fmt.Errorf("integrity_check: %s", res)}
	}
	var tables int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table'").Scan(&tables); err != nil {
		return damagedIf(sqliteSaysDamaged(err), fmt.Errorf("schema count: %w", err))
	}
	if tables == 0 {
		return checkError{errors.New("restored database has no tables")}
	}
	return nil
}

// sqliteSaysDamaged reports whether err is SQLite's own verdict that the
// file is damaged: SQLITE_CORRUPT, or SQLITE_NOTADB (the bytes are not a
// database). An open, I/O, full-disk or permission error is not: it says
// nothing about the file's contents.
func sqliteSaysDamaged(err error) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code() & 0xff {
	case sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB:
		return true
	}
	return false
}

// CheckSaysDamaged reports whether err, a CheckDB or CheckDBContext error,
// is a verdict on the file's contents: it carries ErrCheckFailed, or it is
// SQLite's own SQLITE_CORRUPT or SQLITE_NOTADB from any statement of the
// check, the first PRAGMA included (which CheckDBContext returns unmarked).
// Every other error (the open, I/O, a full disk, permissions, a busy or
// cancelled statement) says nothing about the contents, and a caller that
// can retry should.
func CheckSaysDamaged(err error) bool {
	return errors.Is(err, ErrCheckFailed) || sqliteSaysDamaged(err)
}

// damagedIf marks err as damage (ErrCheckFailed) when damaged is true.
func damagedIf(damaged bool, err error) error {
	if damaged {
		return checkError{err}
	}
	return err
}

// VerifyReplica restores the newest copy of s3://bucket/prefix into a
// throwaway file under dir and proves it opens clean, then deletes it: it is
// VerifyReplicaAt with no target.
func VerifyReplica(ctx context.Context, bucket, prefix, region, dir string) (uint32, error) {
	return VerifyReplicaAt(ctx, bucket, prefix, region, dir, 0)
}

// VerifyReplicaAt restores the replica of the host at s3://bucket/prefix
// (the generation its head.json names, or the root without one:
// ResolveReplica) exactly through transaction
// txid (zero is the newest copy) into a throwaway file under dir and proves
// it opens clean, then deletes it. Pinning is what lets a drill that planned
// a restore record the position it actually tested. With no target it
// returns ErrNoReplica when the prefix has never been replicated to (a
// pinned target the replica cannot reach is an error, see restoreFrom); it
// returns a describing error when the restore or the check fails.
//
// IT DELIBERATELY DOES NOT TAKE THE LEASE, and that is safe in a way Restore
// itself is not. Restore's contract requires the lease because it materializes
// the LIVE database: an unleased restore there can resurrect a stale copy that
// later replicates over the true holder's newer state. Here the output path is
// a temp file that is never replicated from and is removed before return, so
// there is nothing that could shadow anything. What the lease forbids is a
// second WRITER; a reader costs the holder nothing — the box-wide
// `carlos ops restore-verify` has always restored databases that its own
// replicator was actively streaming, and litestream restores a committed
// position rather than a live tail.
//
// ctx bounds all of it: the restore and the integrity scan
// (CheckDBContext). When ctx ends first, the error wraps ctx's own
// (context.Canceled or context.DeadlineExceeded), not a restore or check
// failure, so a caller out of time can abandon the database instead of
// recording it as damaged.
//
// A copy that restored and that CheckDB proved damaged is an error
// wrapping ErrCheckFailed, with the check's own message. A check that
// could not open or read the copy, and a failed restore, keep their own
// error unmarked.
func VerifyReplicaAt(ctx context.Context, bucket, prefix, region, dir string, txid uint64) (uint32, error) {
	return verifyRestored(ctx, prefix, dir, ChangeCounter, func(out string) (bool, error) {
		return restoreForVerify(ctx, out, bucket, prefix, region, ltx.TXID(txid))
	})
}

// VerifyClientAt is VerifyReplicaAt over a replica client the caller has
// built (prefix names the copy in dir only): the same pinned restore,
// check, change counter and sweep.
func VerifyClientAt(ctx context.Context, client litestream.ReplicaClient, prefix, dir string, txid uint64) (uint32, error) {
	return verifyRestored(ctx, prefix, dir, ChangeCounter, func(out string) (bool, error) {
		return restoreRecorded(ctx, client, out, ltx.TXID(txid))
	})
}

// ReplicaReader is the read half of a replica client: list a level and
// open a file, nothing that writes. dbdoor.ReplicaReader is the same
// interface; a planner's listing is one.
type ReplicaReader interface {
	LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error)
	OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error)
}

// VerifyReaderAt is VerifyClientAt over a reader that can only list and
// open (member backups 2a, R2): the nightly drill restores through the
// listing it planned from, so it lists each level once and holds nothing
// that can write. litestream's restore needs a full client, so it is given
// readOnlyClient, whose three writing methods have no body but ErrReadOnly,
// whatever rd is underneath.
func VerifyReaderAt(ctx context.Context, rd ReplicaReader, prefix, dir string, txid uint64) (uint32, error) {
	return VerifyClientAt(ctx, readOnlyClient{rd: rd}, prefix, dir, txid)
}

// VerifyDrillAt lets the nightly drill inspect its clean scratch copy
// before the sweep. Other restore callers keep their ChangeCounter contract.
func VerifyDrillAt(ctx context.Context, rd ReplicaReader, prefix, dir string, txid uint64, inspect func(string) (uint32, error)) (uint32, error) {
	return verifyRestored(ctx, prefix, dir, inspect, func(out string) (bool, error) {
		return restoreRecorded(ctx, readOnlyClient{rd: rd}, out, ltx.TXID(txid))
	})
}

// ErrReadOnly is every write a verify restore's client is asked for.
var ErrReadOnly = errors.New("lease: this replica client is read-only; a verify restore never writes a replica")

// readOnlyClient is a litestream.ReplicaClient made of a ReplicaReader. It
// must never implement litestream.ReplicaClientV3, or Restore would take
// the v0.3 path.
type readOnlyClient struct{ rd ReplicaReader }

func (c readOnlyClient) Type() string               { return "carlos-verify-read-only" }
func (c readOnlyClient) Init(context.Context) error { return nil }
func (c readOnlyClient) SetLogger(*slog.Logger)     {}

func (c readOnlyClient) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	return c.rd.LTXFiles(ctx, level, seek, useMetadata)
}

func (c readOnlyClient) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	return c.rd.OpenLTXFile(ctx, level, minTXID, maxTXID, offset, size)
}

func (c readOnlyClient) WriteLTXFile(context.Context, int, ltx.TXID, ltx.TXID, io.Reader) (*ltx.FileInfo, error) {
	return nil, ErrReadOnly
}

func (c readOnlyClient) DeleteLTXFiles(context.Context, []*ltx.FileInfo) error { return ErrReadOnly }

func (c readOnlyClient) DeleteAll(context.Context) error { return ErrReadOnly }

var _ litestream.ReplicaClient = readOnlyClient{}

// ErrCheckFailed marks a CheckDB error (and so a VerifyReplicaAt error)
// that proves the copy damaged: integrity_check answered something other
// than "ok", SQLite itself reported the file corrupt or not a database, or
// the database has no tables. An error opening or reading the copy is
// never marked: it may be this box's disk, not the replica.
var ErrCheckFailed = errors.New("lease: the restored copy failed its check")

// checkError is a CheckDB damage verdict carrying ErrCheckFailed and
// keeping the check's own message.
type checkError struct{ err error }

func (e checkError) Error() string   { return e.err.Error() }
func (e checkError) Unwrap() []error { return []error{ErrCheckFailed, e.err} }

// verifyRestored is VerifyReplicaAt's body: restore writes the copy at the
// path it is given.
func verifyRestored(ctx context.Context, prefix, dir string, counter func(string) (uint32, error), restore func(out string) (bool, error)) (uint32, error) {
	out := filepath.Join(dir, "verify-"+filepath.Base(prefix)+".db")
	// A retry must not trip over a previous attempt's file: litestream refuses
	// to restore over an existing output path.
	_ = os.Remove(out)
	// Sweep on EVERY path, including a failed check. The sidecars are swept
	// too: CheckDB's "mode=ro" does not stop the driver attaching a WAL, and a
	// drill that left a copy of every tenant's database on the box would be
	// both a disk bug and a data-exposure one. litestream's ".tmp" goes
	// too: litestream removes its own on return, and this costs nothing if
	// it did.
	defer func() {
		_ = os.Remove(out)
		_ = os.Remove(out + ".tmp")
		_ = os.Remove(out + "-wal")
		_ = os.Remove(out + "-shm")
	}()

	restored, err := restore(out)
	if err != nil {
		// A download cut off by ctx surfaces from litestream as whatever
		// its decoder made of the short stream ("decode header: EOF");
		// ctx's own error is the true one.
		if cerr := ctx.Err(); cerr != nil {
			return 0, fmt.Errorf("restore stopped: %w", cerr)
		}
		return 0, fmt.Errorf("restore: %w", err)
	}
	if !restored {
		return 0, ErrNoReplica
	}
	if err := CheckDBContext(ctx, out); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return 0, fmt.Errorf("check stopped: %w", cerr)
		}
		return 0, err
	}
	// The counter is read BEFORE the deferred sweep removes the copy: it is
	// what lets the caller ask the second question, whether this replica is
	// still tracking its source (see ops.replicaFreshness).
	return counter(out)
}

// ChangeCounter reads the SQLite file-change counter: bytes 24-27 of the
// database header, big-endian. SQLite increments it on every write transaction
// that modifies the main database file, which makes it the cheapest honest
// answer to "is this replica still tracking its source?" — compare the number
// on the live database with the number on a restored copy.
//
// It lives here, beside CheckDB and Restore, because both drills need it: the
// box-wide one (internal/ops) and the hibernation one, which restores through
// VerifyReplica.
//
// In WAL mode the counter in the main file only advances at a checkpoint, so a
// source with a hot WAL reads LOWER than reality. That skew is deliberately
// harmless: it can only make a stale replica look current (a missed alarm),
// never a current replica look stale (a false one).
func ChangeCounter(path string) (uint32, error) {
	h, err := ReadHeader(path)
	return h.Counter, err
}

// Header is what the drills read from a SQLite file's header.
type Header struct {
	// Counter is the file change counter, bytes 24-27.
	Counter uint32
	// Mode is bytes 18 and 19, the file format write and read versions:
	// 1 and 1 for a rollback journal, 2 and 2 for WAL.
	Mode [2]byte
}

// sqliteSignature is the 16 bytes every SQLite database begins with.
const sqliteSignature = "SQLite format 3\x00"

// ReadHeader reads path's SQLite header in one read. Nothing in it is
// evidence unless the file carries SQLite's whole 16-byte signature, which
// SQLite itself requires. An error opening the file is returned as it is,
// so os.IsNotExist sees it.
func ReadHeader(path string) (Header, error) {
	f, err := os.Open(path)
	if err != nil {
		return Header{}, err
	}
	defer f.Close()

	var header [28]byte
	if _, err := io.ReadFull(f, header[:]); err != nil {
		return Header{}, fmt.Errorf("read header: %w", err)
	}
	if string(header[:len(sqliteSignature)]) != sqliteSignature {
		return Header{}, fmt.Errorf("not a SQLite database")
	}
	return Header{Counter: binary.BigEndian.Uint32(header[24:28]), Mode: [2]byte{header[18], header[19]}}, nil
}

// HasReplica reports whether the host at s3://bucket/prefix has a replica
// of its own: the seed fallback's question (seeded instances spec §3.4
// step 1). A host with head.json has one, whatever its current generation
// holds (spec 2026-11-12 §6.1): an empty first generation is a host that
// has started, and an empty later one is a fault to report, never a host
// to seed over. Without head.json, the root layout decides: any LTX file
// at any level. A head or listing error is returned, never read as "no
// replica".
func HasReplica(ctx context.Context, bucket, prefix, region string) (bool, error) {
	r, err := ResolveReplica(ctx, bucket, prefix, region)
	if err != nil {
		return false, err
	}
	if r.HeadFound {
		return true, nil
	}
	return hasReplicaIn(ctx, r.Client)
}

// HasReplicaFiles reports whether client lists a recognised LTX file at
// any level, the test restoreFrom uses to tell an empty replica from a
// broken one, for a caller holding its own client (dbdoor's latest-copy
// reads). A listing error is returned, never read as "no files".
func HasReplicaFiles(ctx context.Context, client interface {
	LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error)
}) (bool, error) {
	return hasReplicaIn(ctx, client)
}

// ltxLister is the one replica-client method HasReplica needs.
type ltxLister interface {
	LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error)
}

func hasReplicaIn(ctx context.Context, client ltxLister) (bool, error) {
	for level := 0; level <= litestream.SnapshotLevel; level++ {
		itr, err := client.LTXFiles(ctx, level, 0, false)
		if err != nil {
			return false, err
		}
		found := itr.Next()
		ierr := itr.Err()
		cerr := itr.Close()
		if ierr != nil {
			return false, ierr
		}
		if cerr != nil {
			return false, cerr
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

// TruncateWAL checkpoints path's WAL into the database and truncates it
// (PRAGMA wal_checkpoint(TRUNCATE)), so it is empty, or gone once this,
// the last connection, closes. Region HA's clean release calls it after
// the replica's final sync and close, with every writer proven stopped:
// the local record can then show the WAL empty, which the keep decision
// requires (spec §5.2). The database's content is unchanged; litestream
// resumes over a WAL truncated after a sync to its end incrementally.
// A checkpoint that could not complete (a reader or writer still busy) is
// an error.
func TruncateWAL(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "PRAGMA busy_timeout=5000"); err != nil {
		return fmt.Errorf("open: %w", err)
	}
	var busy, logFrames, checkpointed int
	if err := db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
		return fmt.Errorf("wal_checkpoint: %w", err)
	}
	if busy != 0 {
		return errors.New("wal_checkpoint: the database is busy")
	}
	return db.Close()
}
