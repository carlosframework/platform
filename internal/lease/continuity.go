package lease

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"
)

// Replicate before start (docs/superpowers/specs/2026-11-19-replicate-
// before-start.md, discussion #1290). The invariant: a replica either
// continues, without a gap, the WAL its last clean close left, or starts
// from a full snapshot of the live file, and a wake does not serve until
// one of the two is true.
//
// The clean record says which. A close whose final sync and store close
// succeeded writes it. Every start of replication deletes it first, so a
// crash, a lost meta directory, a restore, a process that wrote while
// nothing replicated, or a repair that failed all leave no record that
// matches, and the next start takes a full image.
//
// The record lives in the agent's own directory (SetContinuityDir), keyed
// by the database path, never beside the database: the app can write
// everything in its instance directory, and a record it could rewrite
// would let it vouch for a gap. With no directory set, nothing is ever
// recorded or trusted, so every start takes a full image.
//
// The start pin keeps a continuous database continuous across a process
// start. While a SQLite reader is held, the WAL can restart at most once
// and no frame written after the reader began can be backfilled, so
// whatever the process writes stays in the WAL until litestream reads it.

// metaPathOf is the replicator's litestream meta directory for dbPath (the
// activator namespace newStore sets).
func metaPathOf(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), ".activator-"+filepath.Base(dbPath)+"-litestream")
}

var continuityDir struct {
	sync.Mutex
	dir string
}

// SetContinuityDir is where this process keeps clean records: a directory
// of the agent's own, outside every instance's tree. Created 0700.
func SetContinuityDir(dir string) error {
	if dir == "" {
		return errors.New("lease: an empty continuity directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("lease: continuity directory: %w", err)
	}
	continuityDir.Lock()
	continuityDir.dir = dir
	continuityDir.Unlock()
	return nil
}

// recordPath is dbPath's clean record: a name derived from the cleaned
// absolute path, in the continuity directory. ok is false with no
// directory set.
func recordPath(dbPath string) (dir, path string, ok bool) {
	continuityDir.Lock()
	dir = continuityDir.dir
	continuityDir.Unlock()
	if dir == "" {
		return "", "", false
	}
	path, err := pathRecord(dir, dbPath)
	return dir, path, err == nil
}

// pathRecord is dbPath's file in dir: a name derived from the cleaned
// absolute path.
func pathRecord(dir, dbPath string) (string, error) {
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(filepath.Clean(abs)))
	return filepath.Join(dir, hex.EncodeToString(sum[:16])+".json"), nil
}

// cleanRecord is the state a clean close left: the database it is for,
// the newest local L0 file, and the database and WAL exactly as they were.
type cleanRecord struct {
	V       int    `json:"v"`
	DB      string `json:"db"`
	TXID    uint64 `json:"txid"`
	DBSize  int64  `json:"db_size"`
	DBMod   int64  `json:"db_mtime_ns"`
	WALSize int64  `json:"wal_size"`
	WALMod  int64  `json:"wal_mtime_ns"`
}

// currentState is the record the files would make now. ok is false when
// the database or the local L0 history cannot be read: nothing to prove
// continuity with.
func currentState(dbPath string) (cleanRecord, bool) {
	fi, err := os.Stat(dbPath)
	if err != nil {
		return cleanRecord{}, false
	}
	rec := cleanRecord{V: 2, DB: filepath.Clean(dbPath), DBSize: fi.Size(), DBMod: fi.ModTime().UnixNano(), WALSize: -1}
	switch wi, err := os.Stat(dbPath + "-wal"); {
	case err == nil:
		rec.WALSize, rec.WALMod = wi.Size(), wi.ModTime().UnixNano()
	case !errors.Is(err, os.ErrNotExist):
		return cleanRecord{}, false
	}
	ents, err := os.ReadDir(filepath.Join(metaPathOf(dbPath), "ltx", "0"))
	if err != nil {
		return cleanRecord{}, false
	}
	for _, e := range ents {
		if _, hi, err := ltx.ParseFilename(e.Name()); err == nil && uint64(hi) > rec.TXID {
			rec.TXID = uint64(hi)
		}
	}
	return rec, rec.TXID != 0
}

// isContinuous reports whether the files are exactly as a clean close left
// them. The record must be a regular file (never a link), for this
// database; anything unreadable is not proof.
func isContinuous(dbPath string) bool {
	_, path, ok := recordPath(dbPath)
	if !ok {
		return false
	}
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var rec cleanRecord
	if json.Unmarshal(raw, &rec) != nil || rec.V != 2 {
		return false
	}
	now, ok := currentState(dbPath)
	return ok && now == rec
}

// closedProven records a close whose last changes are proven uploaded: the
// clean record, and the open save mark removed when the lease held to the
// end (held). A lease lost on the way may mean another box has written the
// replica since, so its mark stays. held is asked only where marks are kept:
// it reads the renewer's health, which notes when it was last read.
func closedProven(dbPath string, held func() bool) {
	noteClean(dbPath)
	if keepsOpenSaves() && held() {
		noteSaved(dbPath)
	}
}

func noteClean(dbPath string) {
	if err := recordClean(dbPath); err != nil {
		log.Printf("lease: %s: clean record: %v (the next start snapshots)", dbPath, err)
	}
}

func noteSaved(dbPath string) {
	if err := clearOpenSave(dbPath); err != nil {
		log.Printf("lease: %s: open save mark: %v (it stays)", dbPath, err)
	}
}

// closeWriteHook runs before each of a close's own disk writes, the clean
// "record" and the "mark" (a test seam for a lease lost during one).
var closeWriteHook = func(write string) {}

// recordClean writes the clean record for dbPath's files as they are now.
// Called only after a final sync and a store close that both succeeded.
func recordClean(dbPath string) error {
	closeWriteHook("record")
	dir, path, ok := recordPath(dbPath)
	if !ok {
		return nil
	}
	rec, ok := currentState(dbPath)
	if !ok {
		return nil // nothing to vouch for: the next start takes a full image
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return putWhole(dir, path, raw)
}

// putWhole puts raw at path in dir, durably and whole. The temporary
// file is a fresh one (O_EXCL), and the rename replaces whatever is at the
// record's name rather than following it.
func putWhole(dir, path string, raw []byte) error {
	f, err := os.CreateTemp(dir, ".clean-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncDir(dir)
}

// clearClean deletes the clean record, durably, before replication of
// dbPath starts.
func clearClean(dbPath string) error {
	dir, path, ok := recordPath(dbPath)
	if !ok {
		return nil
	}
	err := os.Remove(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return err
	}
	return syncDir(dir)
}

// Protection is one database's start: whether it was continuous, and the
// pin that keeps it so until Replicate's litestream holds its own lock.
type Protection struct {
	path       string
	continuous bool
	db         *sql.DB
	tx         *sql.Tx
	// marked is that this start wrote the database's open save mark, and
	// found is the files as it found them, known when seen (opensave.go).
	marked, seen bool
	found        fileState
}

// giveBack drops a start that will not reach Replicate, and with it the mark
// it wrote if nothing has written the database since. A mark that was there
// before is someone else's.
func (p *Protection) giveBack() {
	if p == nil {
		return
	}
	if p.marked && p.seen {
		if now, ok := filesNow(p.path); ok && now == p.found {
			if err := clearOpenSave(p.path); err != nil {
				log.Printf("lease: %s: open save mark: %v (it stays)", p.path, err)
			}
		}
	}
	p.Release()
}

// Continuous reports whether the database was exactly as its last clean
// close left it, and is pinned.
func (p *Protection) Continuous() bool { return p != nil && p.continuous }

// Release drops the pin. Safe on nil and more than once.
func (p *Protection) Release() {
	if p == nil {
		return
	}
	if p.tx != nil {
		_ = p.tx.Rollback()
		p.tx = nil
	}
	if p.db != nil {
		_ = p.db.Close()
		p.db = nil
	}
}

var starts = struct {
	sync.Mutex
	m map[string]*Protection
}{m: map[string]*Protection{}}

// ProtectStart runs before anything that can write dbPath starts. It
// pins the database, decides continuity under the pin, and deletes the
// clean record. Replicate (or Checkpoint) of the same path takes the pin
// over. An error means the start must not happen.
func ProtectStart(dbPath string) (*Protection, error) {
	ReleaseStart(dbPath)
	p, err := protect(dbPath)
	if err != nil {
		return nil, err
	}
	starts.Lock()
	starts.m[dbPath] = p
	starts.Unlock()
	return p, nil
}

// protect pins dbPath first and only then compares the files with the
// clean record, so a process already running cannot write between the
// decision and the pin: anything it wrote before shows in the files, and
// anything after stays in the WAL. A database that cannot be pinned is not
// continuous. The record is deleted before protect returns.
func protect(dbPath string) (*Protection, error) {
	p := &Protection{path: dbPath}
	var err error
	if p.marked, err = markOpenSave(dbPath); err != nil {
		return nil, fmt.Errorf("lease: mark %s: %w", dbPath, err)
	}
	if p.marked {
		p.found, p.seen = filesNow(dbPath)
	}
	pinned, err := p.pin()
	if err != nil {
		p.giveBack()
		return nil, fmt.Errorf("lease: pin %s: %w", dbPath, err)
	}
	p.continuous = pinned && isContinuous(dbPath)
	if err := clearClean(dbPath); err != nil {
		p.giveBack()
		return nil, fmt.Errorf("lease: clear the clean record of %s: %w", dbPath, err)
	}
	return p, nil
}

// Drop releases p if it is still the pending protection of its path (a
// start that will not reach Replicate). A later start's protection of the
// same path is left alone.
func (p *Protection) Drop() {
	if p == nil {
		return
	}
	starts.Lock()
	pending := starts.m[p.path] == p
	if pending {
		delete(starts.m, p.path)
	}
	starts.Unlock()
	if pending {
		p.giveBack()
		return
	}
	p.Release()
}

// ReleaseStart drops dbPath's pending protection, if any: a start that
// will not reach Replicate.
func ReleaseStart(dbPath string) {
	takeStart(dbPath).giveBack()
}

func takeStart(dbPath string) *Protection {
	starts.Lock()
	defer starts.Unlock()
	p := starts.m[dbPath]
	delete(starts.m, dbPath)
	return p
}

// pin opens a read transaction on a WAL-mode database whose WAL and
// shared-memory files already exist (a clean close leaves both). It
// creates nothing and changes no mode: anything else is not pinned, and
// Replicate snapshots instead.
func (p *Protection) pin() (bool, error) {
	for _, f := range []string{p.path + "-wal", p.path + "-shm"} {
		if _, err := os.Stat(f); err != nil {
			return false, nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), pinTimeout)
	defer cancel()
	db, err := sql.Open("sqlite", "file:"+p.path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return false, err
	}
	db.SetMaxOpenConns(1)
	var mode string
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil {
		db.Close()
		return false, err
	}
	if mode != "wal" {
		db.Close()
		return false, nil
	}
	// The transaction outlives ctx: it is held until Release, so it is
	// begun on a context that does not end.
	tx, err := db.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		db.Close()
		return false, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master`).Scan(&n); err != nil {
		_ = tx.Rollback()
		db.Close()
		return false, err
	}
	p.db, p.tx = db, tx
	return true, nil
}

// pinTimeout bounds opening the pin: a database it cannot read within it
// is an error, and the start does not happen.
const pinTimeout = 30 * time.Second

// beginContinuity is where Replicate and Checkpoint decide: the pin a
// ProtectStart left, or, with none, a pin taken now (protect), held by the
// caller through its first sync. A database that cannot be pinned is not
// continuous. The clean record is gone either way once it returns.
func beginContinuity(dbPath string) (*Protection, bool, error) {
	defer continuityDecided()
	if p := takeStart(dbPath); p != nil {
		return p, p.continuous, nil
	}
	p, err := protect(dbPath)
	if err != nil {
		if cerr := clearClean(dbPath); cerr != nil {
			return nil, false, fmt.Errorf("lease: clear the clean record of %s: %w", dbPath, cerr)
		}
		// Whatever runs has run unprotected: the mark is not optional.
		if _, merr := markOpenSave(dbPath); merr != nil {
			return nil, false, fmt.Errorf("lease: mark %s: %w", dbPath, merr)
		}
		log.Printf("lease: %s: %v (the start takes a full image)", dbPath, err)
		return nil, false, nil
	}
	return p, p.continuous, nil
}

// continuityDecided runs as beginContinuity returns: a test's window to
// write the database between the decision and the replication start.
var continuityDecided = func() {}

// firstSyncTimeout bounds the forced first sync that takes litestream's
// read lock. A full image's upload, litestream's or a snapshot, gets
// gapSnapshotTimeout plus the time the database's size takes at
// gapSnapshotMinRate bytes a second, so a large database stays wakeable.
// Any of them failing fails the start.
var (
	firstSyncTimeout         = 30 * time.Second
	gapSnapshotTimeout       = 2 * time.Minute
	gapSnapshotMinRate int64 = 1 << 20
	firstSyncRetryBase       = 100 * time.Millisecond
)

// imageBudget is the time a full image of path's database may take.
func imageBudget(path string) time.Duration {
	d := gapSnapshotTimeout
	if fi, err := os.Stat(path); err == nil && gapSnapshotMinRate > 0 {
		d += time.Duration(float64(fi.Size()) / float64(gapSnapshotMinRate) * float64(time.Second))
	}
	return d
}

// firstSync is litestream's first sync, which takes its read lock and
// reads the replica's position. A continuous, pinned start retries a
// failure until firstSyncTimeout: a replica listing that fails once must
// not fail a wake whose WAL the pin holds anyway. An unproven start does
// not wait.
//
// The Sync runs under a context of its own that ends only if the start
// fails (#1443). litestream opens its read lock, the long-running read
// transaction that stops anyone else restarting the WAL over frames it has
// not read yet, with BeginTx on this first Sync's context (litestream
// 0.5.14 db.go:1132), and database/sql rolls a transaction back when its
// context ends. Under the caller's context the lock died as firstSync
// returned, litestream went on believing it held it, and until its next own
// checkpoint an app's autocheckpoint could restart the WAL and the replica
// silently lost every frame written since litestream's last read.
func firstSync(ctx context.Context, db *litestream.DB, continuous bool) error {
	timeout := firstSyncTimeout
	if !continuous {
		// #1786: an unproven start's first sync builds the full image
		// locally (DB.ForceFullSync), so it gets the image's budget.
		timeout = max(timeout, imageBudget(db.Path()))
	}
	sctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// Never cancelled once the start succeeds: litestream rolls the read
	// transaction back itself when the store closes.
	life, abandon := context.WithCancel(context.WithoutCancel(ctx))
	syncOnce := func() error {
		done := make(chan error, 1)
		go func() { done <- db.Sync(life) }()
		select {
		case err := <-done:
			return err
		case <-sctx.Done():
			// End the Sync's replica reads too, and wait for it, so the
			// caller's store close does not race a Sync still running.
			abandon()
			<-done
			return sctx.Err()
		}
	}
	wait := firstSyncRetryBase
	for {
		err := syncOnce()
		if life.Err() != nil {
			// Abandoned (the start's time ran out): terminal, whatever
			// the Sync returned, so no start succeeds holding a read lock
			// whose context has already ended.
			return errors.Join(err, sctx.Err())
		}
		if err == nil && db.PageSize() == 0 {
			err = errors.New("the database did not initialize")
		}
		if err == nil {
			return nil
		}
		if !continuous {
			abandon()
			return err
		}
		select {
		case <-sctx.Done():
			abandon()
			return errors.Join(err, sctx.Err())
		case <-time.After(wait):
		}
		wait = min(wait*2, 2*time.Second)
	}
}

// startProtected is the first sync of a replication start, and, when
// continuity is not proven, the full image the replica restarts from. It
// returns once litestream holds its read lock and the replica either
// continues or holds that image, uploaded, or with the error that means
// the start must not serve.
//
// The image is litestream's own when its first sync was a full one (a
// first replication, or a WAL it could see was truncated or removed): the
// replica sync that uploads it must succeed before this returns.
// Otherwise a snapshot of the live file is written to the replica now. The
// first sync's own level 0 file, a full image too (#1786), is then still
// uploading. With fenced set, the start waits for it as well: the write
// fence counts from the start and would stop an instance whose image takes
// longer than the fence allows, before it wrote anything. A continuous
// start waits for its first sync's file too, if there is one: a migration
// in the process, or a WAL that restarted under the pin, can make that as
// large as the database.
//
// before is newestLocalL0 as it was before the store opened: from then on
// the database monitor may make the first sync itself.
func startProtected(ctx context.Context, db *litestream.DB, before ltx.TXID, continuous, fenced bool) error {
	if _, err := os.Stat(db.Path()); errors.Is(err, os.ErrNotExist) {
		// A first start whose process has not created its file: nothing
		// to lose. Local state was reset, so litestream's first sync of
		// the file is a full image.
		return nil
	}
	if err := firstSync(ctx, db, continuous); err != nil {
		return fmt.Errorf("lease: first sync of %s: %w", db.Path(), err)
	}
	if continuous && !fenced {
		return nil
	}
	// Read at once: what the monitor captures from here on is not this
	// start's to wait for.
	pos, err := db.Pos()
	if err != nil {
		return fmt.Errorf("lease: position of %s: %w", db.Path(), err)
	}
	if continuous {
		if pos.TXID == before {
			return nil // the first sync captured nothing
		}
		return awaitFirstUpload(ctx, db, pos.TXID)
	}
	sctx, cancel := context.WithTimeout(ctx, imageBudget(db.Path()))
	defer cancel()
	if path, ok := firstLocalL0After(db, before); ok && fullImage(path) {
		if err := awaitUploaded(sctx, db, pos.TXID); err != nil {
			return fmt.Errorf("lease: upload of %s's full image: %w", db.Path(), err)
		}
		log.Printf("lease: %s: continuity with the last clean close not proven; full image %s uploaded before serving", db.Path(), filepath.Base(path))
		return nil
	}
	pos, info, err := writeSnapshot(sctx, db)
	// The app can have put its whole log into the database file just before
	// the first sync, and its commits then start the log again under the
	// snapshot, which is dropped (#2144). Our read lock is still on the
	// database file alone, and the new log can't begin again under that; a
	// checkpoint of ours before the next try can move the lock, so there are a
	// few, all in the one budget.
	for try := 1; errors.Is(err, litestream.ErrWALChanged) && try < snapshotTries; try++ {
		log.Printf("lease: %s: the app's log began again while the start's snapshot was read; reading it again", db.Path())
		pos, info, err = writeSnapshot(sctx, db)
	}
	if err != nil {
		if pos.TXID == 0 {
			return fmt.Errorf("lease: snapshot of %s (continuity not proven): %w", db.Path(), err)
		}
		// An upload can fail to answer after the store has the file. The
		// daily snapshot can't have written it: Replicate holds that back.
		have, lerr := db.Replica.MaxLTXFileInfo(sctx, litestream.SnapshotLevel)
		if lerr != nil || have.MinTXID != 1 || have.MaxTXID < pos.TXID {
			return fmt.Errorf("lease: snapshot of %s (continuity not proven): %w", db.Path(), err)
		}
		info = &have
	}
	log.Printf("lease: %s: continuity with the last clean close not proven; snapshot 1-%s written before serving", db.Path(), info.MaxTXID)
	if !fenced {
		return nil
	}
	return awaitFirstUpload(ctx, db, pos.TXID)
}

// awaitFirstUpload waits until what a fenced start itself captured, level 0
// to txid, is in the replica, within a full image's time of its own. A
// failure is retried for firstSyncTimeout, with a last try at its end:
// about as long as the fence would have given it.
func awaitFirstUpload(ctx context.Context, db *litestream.DB, txid ltx.TXID) error {
	ictx, stop := context.WithTimeout(ctx, imageBudget(db.Path()))
	defer stop()
	wait := firstSyncRetryBase
	for retryUntil := time.Now().Add(firstSyncTimeout); ; wait = min(wait*2, 2*time.Second) {
		err := awaitUploaded(ictx, db, txid)
		if err == nil {
			return nil
		}
		if left := time.Until(retryUntil); ictx.Err() == nil && left > 0 {
			select {
			case <-ictx.Done():
			case <-time.After(min(wait, left)):
				continue
			}
		}
		return fmt.Errorf("lease: first upload of %s, before its write fence: %w", db.Path(), err)
	}
}

// beforeImageSync, when set, runs before awaitUploaded's own replica
// sync: tests only, to let the monitor take the upload first.
var beforeImageSync func()

// awaitUploaded syncs the replica and waits until it holds the level 0 file
// txid, ending at ctx's end whoever holds the upload, this sync or the
// replica monitor's: a hung upload ends with the caller's store close. A
// later file, one the process wrote meanwhile, is not this wait's: neither
// its failure nor its upload's time counts.
func awaitUploaded(ctx context.Context, db *litestream.DB, txid ltx.TXID) error {
	// Sync the replica here, monitor or not (#1786): a monitor whose
	// first pass ran before the image was written waits a whole sync
	// interval (5 minutes, or a day) before its next. Replica.Sync waits
	// for the monitor's own upload without regard to ctx, so it runs
	// apart and this returns at ctx's end whoever holds the upload; the
	// caller's store close then ends the monitor's.
	if beforeImageSync != nil {
		beforeImageSync()
	}
	if db.Replica.Pos().TXID >= txid {
		return nil
	}
	done := make(chan error, 1)
	go func() { done <- db.Replica.Sync(ctx) }()
	look := time.NewTicker(50 * time.Millisecond)
	defer look.Stop()
	for {
		select {
		case err := <-done:
			if err == nil {
				return nil // it uploads to the local position, txid or later
			}
			// The sync goes on past txid, and a failure there clears the
			// position it had reached: ask the store.
			if have, lerr := db.Replica.MaxLTXFileInfo(ctx, 0); lerr == nil && have.MaxTXID >= txid {
				return nil
			}
			return err
		case <-look.C:
			// This sync or the monitor's may be past txid, on a later file.
			if db.Replica.Pos().TXID >= txid {
				return nil
			}
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) && db.Replica.Pos().TXID >= txid {
				return nil // stored since the last look
			}
			return fmt.Errorf("the replica's upload did not finish: %w", ctx.Err())
		}
	}
}

// newestLocalL0 is the highest TXID among the local L0 files (0: none).
func newestLocalL0(db *litestream.DB) ltx.TXID {
	ents, _ := os.ReadDir(db.LTXLevelDir(0))
	var hi ltx.TXID
	for _, e := range ents {
		if _, max, err := ltx.ParseFilename(e.Name()); err == nil && max > hi {
			hi = max
		}
	}
	return hi
}

// firstLocalL0After is the oldest local L0 file starting after txid: the
// first file this start's sync wrote.
func firstLocalL0After(db *litestream.DB, txid ltx.TXID) (string, bool) {
	ents, err := os.ReadDir(db.LTXLevelDir(0))
	if err != nil {
		return "", false
	}
	var lo, hi ltx.TXID
	for _, e := range ents {
		min, max, err := ltx.ParseFilename(e.Name())
		if err != nil || min <= txid {
			continue
		}
		if lo == 0 || min < lo {
			lo, hi = min, max
		}
	}
	if lo == 0 {
		return "", false
	}
	return db.LTXPath(0, lo, hi), true
}

// fullImage reports whether the LTX file at path holds every page of its
// database, 1 to its commit less SQLite's lock page: what litestream
// writes when it snapshots. An incremental file stops being contiguous at
// its first unchanged page, so this reads only that far. Anything
// unreadable is not a full image.
func fullImage(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	dec := ltx.NewDecoder(f)
	if err := dec.DecodeHeader(); err != nil {
		return false
	}
	h := dec.Header()
	lock := ltx.LockPgno(h.PageSize)
	buf := make([]byte, h.PageSize)
	want := uint32(1)
	for {
		if want == lock {
			want++
		}
		var ph ltx.PageHeader
		if err := dec.DecodePage(&ph, buf); err == io.EOF {
			break
		} else if err != nil || ph.Pgno != want {
			return false
		}
		want++
	}
	if want == lock {
		want++
	}
	return h.Commit > 0 && want > h.Commit
}

// snapshotTries is how many snapshots a start reads when the app's log begins
// again under each.
const snapshotTries = 4

// writeSnapshot stores a snapshot of db as it is now and answers the position
// it is of, which is zero when it could not be read. It closes its reader on
// every outcome (snapshotWithin says why).
func writeSnapshot(ctx context.Context, db *litestream.DB) (ltx.Pos, *ltx.FileInfo, error) {
	pos, rd, err := db.SnapshotReader(ctx)
	if err != nil {
		return ltx.Pos{}, nil, err
	}
	if c, ok := rd.(io.Closer); ok {
		defer c.Close()
	}
	info, err := db.Replica.Client.WriteLTXFile(ctx, litestream.SnapshotLevel, 1, pos.TXID, rd)
	return pos, info, err
}
