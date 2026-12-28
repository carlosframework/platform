package litestream

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc64"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/superfly/ltx"
	"modernc.org/sqlite"

	"github.com/benbjohnson/litestream/internal"
)

// Default DB settings.
const (
	DefaultMonitorInterval      = 1 * time.Second
	DefaultCheckpointInterval   = 1 * time.Minute
	DefaultBusyTimeout          = 1 * time.Second
	DefaultMinCheckpointPageN   = 1000
	DefaultTruncatePageN        = 121359 // ~500MB with 4KB page size
	DefaultShutdownSyncTimeout  = 30 * time.Second
	DefaultShutdownSyncInterval = 500 * time.Millisecond

	// Sync error backoff configuration.
	// When sync errors occur repeatedly (e.g., disk full), backoff doubles each time.
	DefaultSyncBackoffMax = 5 * time.Minute  // Maximum backoff between retries
	SyncErrorLogInterval  = 30 * time.Second // Rate-limit repeated error logging
)

// DB represents a managed instance of a SQLite database in the file system.
//
// Checkpoint Strategy:
// Litestream uses a progressive 3-tier checkpoint approach to balance WAL size
// management with write availability:
//
//  1. MinCheckpointPageN (PASSIVE): Non-blocking checkpoint at ~1k pages (~4MB).
//     Attempts checkpoint but allows concurrent readers/writers.
//
//  2. CheckpointInterval (PASSIVE): Time-based non-blocking checkpoint.
//     Ensures regular checkpointing even with low write volume.
//
//  3. TruncatePageN (TRUNCATE): Blocking checkpoint at ~121k pages (~500MB).
//     Emergency brake for runaway WAL growth. Can block writes while waiting
//     for long-lived read transactions. Configurable/disableable.
//
// The RESTART checkpoint mode was permanently removed due to production issues
// with indefinite write blocking (issue #724). All checkpoints now use either
// PASSIVE (non-blocking) or TRUNCATE (emergency only) modes.
type DB struct {
	mu        sync.RWMutex
	execMu    sync.Mutex
	rowOwed   ltx.TXID      // the position a snapshot left without a row of ours after it, 0 for none; execMu
	held      atomic.Int32  // no snapshot begins while this is over 0 (HoldSnapshots)
	damaged   [2]uint32     // the salts of a WAL that SQLite has more commits in than we could copy; execMu
	path      string        // part to database
	metaPath  string        // Path to the database metadata.
	db        *sql.DB       // target database
	f         *os.File      // long-running db file descriptor
	walKeeper *sql.Conn     // see setPersistWAL
	rtx       *sql.Tx       // long running read transaction
	pageSize  int           // page size, in bytes
	notify    chan struct{} // closes on WAL change
	chkMu     sync.RWMutex  // checkpoint lock

	// carlos patch: the snapshot being read, which holds chkMu. There is one
	// at a time (turn), as each moves the read lock, under which it reads.
	// moved counts how often that lock was moved or let go.
	snapshots struct {
		sync.Mutex
		turn  chan struct{}
		moved atomic.Int64
		wg    sync.WaitGroup // their encoders
		m     map[*runningSnapshot]struct{}
	}
	opened    bool // true if Open() was called and Close() not yet called
	syncState syncState
	syncDiag  diagState

	// last file info for each level
	maxLTXFileInfos struct {
		sync.Mutex
		m     map[int]*ltx.FileInfo
		drops int // carlos #2144: how often something was dropped from m
	}

	// Cached position from the latest L0 LTX file.
	// nil means cache is invalid; non-nil is the cached position.
	pos struct {
		sync.Mutex
		value *ltx.Pos
	}

	fileInfo os.FileInfo // db info cached during init
	dirInfo  os.FileInfo // parent dir info cached during init

	ctx    context.Context
	cancel func()
	wg     sync.WaitGroup
	Done   <-chan struct{}

	// Metrics
	dbSizeGauge                 prometheus.Gauge
	walSizeGauge                prometheus.Gauge
	totalWALBytesCounter        prometheus.Counter
	txIDGauge                   prometheus.Gauge
	syncNCounter                prometheus.Counter
	syncErrorNCounter           prometheus.Counter
	syncSecondsCounter          prometheus.Counter
	checkpointNCounterVec       *prometheus.CounterVec
	checkpointErrorNCounterVec  *prometheus.CounterVec
	checkpointSecondsCounterVec *prometheus.CounterVec

	// Minimum threshold of WAL size, in pages, before a passive checkpoint.
	// A passive checkpoint will attempt a checkpoint but fail if there are
	// active transactions occurring at the same time.
	//
	// Uses PASSIVE checkpoint mode (non-blocking). Keeps WAL size manageable
	// for faster restores. Default: 1000 pages (~4MB with 4KB page size).
	MinCheckpointPageN int

	// Threshold of WAL size, in pages, before a forced truncation checkpoint.
	// A forced truncation checkpoint will block new transactions and wait for
	// existing transactions to finish before issuing a checkpoint and
	// truncating the WAL.
	//
	// Uses TRUNCATE checkpoint mode (blocking). Prevents unbounded WAL growth
	// from long-lived read transactions. Default: 121359 pages (~500MB with 4KB
	// page size). Set to 0 to disable forced truncation (use with caution as
	// WAL can grow unbounded if read transactions prevent checkpointing).
	TruncatePageN int

	// Time between automatic checkpoints in the WAL. This is done to allow
	// more fine-grained WAL files so that restores can be performed with
	// better precision.
	//
	// Uses PASSIVE checkpoint mode (non-blocking). Default: 1 minute.
	// Set to 0 to disable time-based checkpoints.
	CheckpointInterval time.Duration

	// Frequency at which to perform db sync.
	MonitorInterval time.Duration

	// The timeout to wait for EBUSY from SQLite.
	BusyTimeout time.Duration

	// Minimum time to retain L0 files after they have been compacted into L1.
	L0Retention time.Duration

	// VerifyCompaction enables post-compaction TXID consistency verification.
	// When enabled, verifies that files at the destination level have
	// contiguous TXID ranges after each compaction.
	VerifyCompaction bool

	// RetentionEnabled controls whether Litestream actively deletes old files
	// during retention enforcement. When false, cloud provider lifecycle
	// policies handle retention instead. Local file cleanup still occurs.
	RetentionEnabled bool

	// Remote replica for the database.
	// Must be set before calling Open().
	Replica *Replica

	// Compactor handles shared compaction logic.
	// Created in NewDB with nil client; client set once in Open() from Replica.Client.
	compactor *Compactor

	// Shutdown sync retry settings.
	// ShutdownSyncTimeout is the total time to retry syncing on shutdown.
	// ShutdownSyncInterval is the time between retry attempts.
	ShutdownSyncTimeout  time.Duration
	ShutdownSyncInterval time.Duration

	// lastSuccessfulSyncAt tracks when replication last succeeded.
	// Used by heartbeat monitoring to determine if a ping should be sent.
	lastSuccessfulSyncMu sync.RWMutex
	lastSuccessfulSyncAt time.Time

	// Where to send log messages, defaults to global slog with database epath.
	Logger *slog.Logger

	// fullNextSync (carlos #1786) makes the next sync a full image of the
	// database file and the whole current WAL, whatever verify finds, and
	// is cleared once that sync's L0 file is in place. The lease package
	// sets it when a start cannot prove continuity with the last clean
	// close: the WAL may then hide frames backfilled while nothing
	// replicated, and an incremental L0 would be a partial delta that a
	// later compaction merges with older L0 files.
	fullNextSync atomic.Bool

	// allCopied (carlos #2140) says that a WAL restart loses nothing: every
	// frame that rtx lets a restart overwrite is in an LTX file.
	//
	// rtx is what makes that knowable. A restart needs every frame of the
	// WAL backfilled and no reader inside it. While rtx is held, frames
	// written after it began cannot be backfilled, so the WAL restarts at
	// most once, and only over frames that were there when rtx began. A
	// sync that starts after rtx and reads to the end has copied those. So
	// allCopied is set by such a sync, and is false again once rtx is let
	// go. verify needs nothing else, and looks for no traces in the WAL: a
	// second restart or a size limit removes them. Guarded by execMu.
	allCopied bool

	// resumed is the TXID of the snapshot this database resumed from
	// (checkDatabaseBehindReplica), until something newer is uploaded.
	resumed atomic.Uint64
}

// syncState holds mutable sync-tracking fields extracted from DB.
// These fields are threaded through sync/checkpoint methods via pointer.
type syncState struct {
	// syncedSinceCheckpoint tracks whether any data has been synced since
	// the last checkpoint. Used to prevent time-based checkpoints from
	// triggering when there are no actual database changes, which would
	// otherwise create unnecessary LTX files. See issue #896.
	syncedSinceCheckpoint bool

	// lastSyncedWALOffset tracks the logical end of the WAL content after
	// the last successful sync. This is the WALOffset + WALSize from the
	// last LTX file. Used for checkpoint threshold decisions instead of
	// file size, which may include stale frames with old salt values after
	// a checkpoint. This prevents issue #997 where PASSIVE checkpoints
	// trigger a feedback loop because stale file size exceeds threshold.
	lastSyncedWALOffset int64
}

type syncExecutor struct {
	state      syncState
	pos        ltx.Pos
	posChanged bool
	l0FileInfo *ltx.FileInfo
	synced     bool
	verified   bool // carlos #2140: see verifyWithExecutor
}

type diagOp string

const (
	diagOpSync       diagOp = "sync"
	diagOpCheckpoint diagOp = "checkpoint"
)

type diagPhase string

const (
	diagPhaseStarting                       diagPhase = "starting"
	diagPhaseEnsureWAL                      diagPhase = "ensure_wal"
	diagPhaseVerifyAndSync                  diagPhase = "verify_and_sync"
	diagPhaseCheckpointIfNeeded             diagPhase = "checkpoint_if_needed"
	diagPhaseUpdateMetrics                  diagPhase = "update_metrics"
	diagPhaseVerify                         diagPhase = "verify"
	diagPhaseSyncOpenLTX                    diagPhase = "sync_open_ltx"
	diagPhaseSyncPageMap                    diagPhase = "sync_page_map"
	diagPhaseSyncPrepareLTX                 diagPhase = "sync_prepare_ltx"
	diagPhaseWriteLTXFromDB                 diagPhase = "write_ltx_from_db"
	diagPhaseWriteLTXFromWAL                diagPhase = "write_ltx_from_wal"
	diagPhaseCloseLTX                       diagPhase = "close_ltx"
	diagPhaseFsyncLTX                       diagPhase = "fsync_ltx"
	diagPhaseRenameLTX                      diagPhase = "rename_ltx"
	diagPhaseSyncComplete                   diagPhase = "sync_complete"
	diagPhaseCheckpointLock                 diagPhase = "checkpoint_lock"
	diagPhaseCheckpointReadWALHeader        diagPhase = "checkpoint_read_wal_header"
	diagPhaseCheckpointCopyBefore           diagPhase = "checkpoint_copy_before"
	diagPhaseCheckpointExec                 diagPhase = "checkpoint_exec"
	diagPhaseCheckpointVerifyRestart        diagPhase = "checkpoint_verify_restart"
	diagPhaseCheckpointSnapshotBoundaryLock diagPhase = "checkpoint_snapshot_boundary_lock"
	diagPhaseCheckpointSnapshotBoundary     diagPhase = "checkpoint_snapshot_boundary"
)

type diagState struct {
	sync.RWMutex
	active              bool
	operation           diagOp
	phase               diagPhase
	startedAt           time.Time
	updatedAt           time.Time
	txID                ltx.TXID
	walSize             int64
	lastSyncedWALOffset int64
	snapshotting        bool
	checkpointMode      string
	reason              string
	err                 string
}

// SyncDiagnostic reports the latest DB sync/checkpoint activity.
type SyncDiagnostic struct {
	Path                string     `json:"path"`
	Active              bool       `json:"active"`
	Operation           string     `json:"operation,omitempty"`
	Phase               string     `json:"phase,omitempty"`
	StartedAt           *time.Time `json:"started_at,omitempty"`
	UpdatedAt           *time.Time `json:"updated_at,omitempty"`
	ElapsedSeconds      float64    `json:"elapsed_seconds,omitempty"`
	TXID                uint64     `json:"txid,omitempty"`
	WALSize             int64      `json:"wal_size,omitempty"`
	LastSyncedWALOffset int64      `json:"last_synced_wal_offset,omitempty"`
	Snapshotting        bool       `json:"snapshotting,omitempty"`
	CheckpointMode      string     `json:"checkpoint_mode,omitempty"`
	Reason              string     `json:"reason,omitempty"`
	Error               string     `json:"error,omitempty"`
}

// NewDB returns a new instance of DB for a given path.
func NewDB(path string) *DB {
	dir, file := filepath.Split(path)

	db := &DB{
		path:     path,
		metaPath: filepath.Join(dir, "."+file+MetaDirSuffix),
		notify:   make(chan struct{}),

		MinCheckpointPageN:   DefaultMinCheckpointPageN,
		TruncatePageN:        DefaultTruncatePageN,
		CheckpointInterval:   DefaultCheckpointInterval,
		MonitorInterval:      DefaultMonitorInterval,
		BusyTimeout:          DefaultBusyTimeout,
		L0Retention:          DefaultL0Retention,
		RetentionEnabled:     true,
		ShutdownSyncTimeout:  DefaultShutdownSyncTimeout,
		ShutdownSyncInterval: DefaultShutdownSyncInterval,
		Logger:               slog.With(LogKeyDB, filepath.Base(path)),
	}
	db.maxLTXFileInfos.m = make(map[int]*ltx.FileInfo)
	db.snapshots.turn = make(chan struct{}, 1)

	db.dbSizeGauge = dbSizeGaugeVec.WithLabelValues(db.path)
	db.walSizeGauge = walSizeGaugeVec.WithLabelValues(db.path)
	db.totalWALBytesCounter = totalWALBytesCounterVec.WithLabelValues(db.path)
	db.txIDGauge = txIDIndexGaugeVec.WithLabelValues(db.path)
	db.syncNCounter = syncNCounterVec.WithLabelValues(db.path)
	db.syncErrorNCounter = syncErrorNCounterVec.WithLabelValues(db.path)
	db.syncSecondsCounter = syncSecondsCounterVec.WithLabelValues(db.path)
	db.checkpointNCounterVec = checkpointNCounterVec.MustCurryWith(prometheus.Labels{"db": db.path})
	db.checkpointErrorNCounterVec = checkpointErrorNCounterVec.MustCurryWith(prometheus.Labels{"db": db.path})
	db.checkpointSecondsCounterVec = checkpointSecondsCounterVec.MustCurryWith(prometheus.Labels{"db": db.path})

	db.ctx, db.cancel = context.WithCancel(context.Background())

	// Initialize compactor with nil client (set once in Open() from Replica.Client).
	db.compactor = NewCompactor(nil, db.Logger.With(LogKeySubsystem, LogSubsystemCompactor))
	db.compactor.LocalFileOpener = db.openLocalLTXFile
	db.compactor.LocalFileDeleter = db.deleteLocalLTXFile
	db.compactor.CompactionVerifyErrorCounter = compactionVerifyErrorCounterVec.WithLabelValues(db.path)
	db.compactor.CacheGetter = func(level int) (*ltx.FileInfo, bool) {
		db.maxLTXFileInfos.Lock()
		defer db.maxLTXFileInfos.Unlock()
		info, ok := db.maxLTXFileInfos.m[level]
		return info, ok
	}
	db.compactor.CacheSetter = func(level int, info *ltx.FileInfo) {
		db.maxLTXFileInfos.Lock()
		defer db.maxLTXFileInfos.Unlock()
		db.maxLTXFileInfos.m[level] = info
	}

	return db
}

// SetLogger updates the database logger and propagates to subsystems.
func (db *DB) SetLogger(logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	db.Logger = logger
	if db.compactor != nil {
		db.compactor.setLogger(logger.With(LogKeySubsystem, LogSubsystemCompactor))
	}
	if db.Replica != nil && db.Replica.Client != nil {
		db.Replica.Client.SetLogger(db.Replica.Logger())
	}
}

// SQLDB returns a reference to the underlying sql.DB connection.
func (db *DB) SQLDB() *sql.DB {
	return db.db
}

// Path returns the path to the database.
func (db *DB) Path() string {
	return db.path
}

// SyncDiagnostic returns the latest sync/checkpoint diagnostic snapshot.
func (db *DB) SyncDiagnostic() SyncDiagnostic {
	db.syncDiag.RLock()
	defer db.syncDiag.RUnlock()

	diag := SyncDiagnostic{
		Path:                db.path,
		Active:              db.syncDiag.active,
		Operation:           string(db.syncDiag.operation),
		Phase:               string(db.syncDiag.phase),
		TXID:                uint64(db.syncDiag.txID),
		WALSize:             db.syncDiag.walSize,
		LastSyncedWALOffset: db.syncDiag.lastSyncedWALOffset,
		Snapshotting:        db.syncDiag.snapshotting,
		CheckpointMode:      db.syncDiag.checkpointMode,
		Reason:              db.syncDiag.reason,
		Error:               db.syncDiag.err,
	}
	if !db.syncDiag.startedAt.IsZero() {
		startedAt := db.syncDiag.startedAt
		diag.StartedAt = &startedAt
	}
	if !db.syncDiag.updatedAt.IsZero() {
		updatedAt := db.syncDiag.updatedAt
		diag.UpdatedAt = &updatedAt
	}
	if !db.syncDiag.startedAt.IsZero() {
		end := db.syncDiag.updatedAt
		if db.syncDiag.active || end.IsZero() {
			end = time.Now()
		}
		diag.ElapsedSeconds = end.Sub(db.syncDiag.startedAt).Seconds()
	}
	return diag
}

func (db *DB) beginSyncDiag(operation diagOp) {
	now := time.Now()
	walSize, _ := db.walFileSize()

	db.syncDiag.Lock()
	db.syncDiag.active = true
	db.syncDiag.operation = operation
	db.syncDiag.phase = diagPhaseStarting
	db.syncDiag.startedAt = now
	db.syncDiag.updatedAt = now
	db.syncDiag.txID = 0
	db.syncDiag.walSize = walSize
	db.syncDiag.lastSyncedWALOffset = db.syncState.lastSyncedWALOffset
	db.syncDiag.snapshotting = false
	db.syncDiag.checkpointMode = ""
	db.syncDiag.reason = ""
	db.syncDiag.err = ""
	db.syncDiag.Unlock()
}

func (db *DB) setSyncDiagPhase(phase diagPhase, updates ...func(*diagState)) {
	db.syncDiag.Lock()
	defer db.syncDiag.Unlock()
	if !db.syncDiag.active {
		return
	}
	db.syncDiag.phase = phase
	db.syncDiag.updatedAt = time.Now()
	for _, update := range updates {
		update(&db.syncDiag)
	}
}

func (db *DB) finishSyncDiag(err error) {
	db.syncDiag.Lock()
	defer db.syncDiag.Unlock()
	if !db.syncDiag.active {
		return
	}
	db.syncDiag.active = false
	db.syncDiag.updatedAt = time.Now()
	if err != nil {
		db.syncDiag.err = err.Error()
	}
}

// IsOpen returns true if the database has been opened.
func (db *DB) IsOpen() bool {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return db.opened
}

// WALPath returns the path to the database's WAL file.
func (db *DB) WALPath() string {
	return db.path + "-wal"
}

// MetaPath returns the path to the database metadata.
func (db *DB) MetaPath() string {
	return db.metaPath
}

// SetMetaPath sets the path to database metadata.
func (db *DB) SetMetaPath(path string) {
	db.metaPath = path
}

// LTXDir returns path of the root LTX directory.
func (db *DB) LTXDir() string {
	return filepath.Join(db.metaPath, "ltx")
}

// ResetLocalState removes local LTX files, forcing a fresh snapshot on next sync.
// This is useful for recovering from corrupted or missing LTX files.
// The database file itself is not modified.
func (db *DB) ResetLocalState(ctx context.Context) error {
	db.Logger.Info("resetting local litestream state",
		"meta_path", db.metaPath,
		"ltx_dir", db.LTXDir())

	// Remove all LTX files
	if err := os.RemoveAll(db.LTXDir()); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove ltx directory: %w", err)
	}

	// Clear cached LTX file info
	db.maxLTXFileInfos.Lock()
	db.maxLTXFileInfos.m = make(map[int]*ltx.FileInfo)
	db.maxLTXFileInfos.drops++
	db.maxLTXFileInfos.Unlock()

	db.resumed.Store(0) // CARLOS patch: its marker went with the files
	db.invalidatePosCache()

	db.Logger.Info("local state reset complete, next sync will create fresh snapshot")
	return nil
}

// LTXLevelDir returns path of the given LTX compaction level.
// Panics if level is negative.
func (db *DB) LTXLevelDir(level int) string {
	return filepath.Join(db.LTXDir(), strconv.Itoa(level))
}

// LTXPath returns the local path of a single LTX file.
// Panics if level or either txn ID is negative.
func (db *DB) LTXPath(level int, minTXID, maxTXID ltx.TXID) string {
	assert(level >= 0, "level cannot be negative")
	return filepath.Join(db.LTXLevelDir(level), ltx.FormatFilename(minTXID, maxTXID))
}

// openLocalLTXFile opens a local LTX file for reading.
// Used by the Compactor to prefer local files over remote.
func (db *DB) openLocalLTXFile(level int, minTXID, maxTXID ltx.TXID) (io.ReadCloser, error) {
	return os.Open(db.LTXPath(level, minTXID, maxTXID))
}

// deleteLocalLTXFile deletes a local LTX file.
// Used by the Compactor for retention enforcement.
func (db *DB) deleteLocalLTXFile(level int, minTXID, maxTXID ltx.TXID) error {
	path := db.LTXPath(level, minTXID, maxTXID)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	if level == 0 {
		db.invalidatePosCache()
	}
	return nil
}

// MaxLTX returns the last LTX file written to level 0.
func (db *DB) MaxLTX() (minTXID, maxTXID ltx.TXID, err error) {
	ents, err := os.ReadDir(db.LTXLevelDir(0))
	if os.IsNotExist(err) {
		return 0, 0, nil // no LTX files written
	} else if err != nil {
		return 0, 0, err
	}

	// Find highest txn ID.
	for _, ent := range ents {
		if min, max, err := ltx.ParseFilename(ent.Name()); err != nil {
			continue // invalid LTX filename
		} else if max > maxTXID {
			minTXID, maxTXID = min, max
		}
	}
	return minTXID, maxTXID, nil
}

// FileInfo returns the cached file stats for the database file when it was initialized.
func (db *DB) FileInfo() os.FileInfo {
	return db.fileInfo
}

// DirInfo returns the cached file stats for the parent directory of the database file when it was initialized.
func (db *DB) DirInfo() os.FileInfo {
	return db.dirInfo
}

// Pos returns the current replication position of the database.
// The result is cached and invalidated when L0 LTX files change.
func (db *DB) Pos() (ltx.Pos, error) {
	db.pos.Lock()
	defer db.pos.Unlock()

	if db.pos.value != nil {
		return *db.pos.value, nil
	}

	minTXID, maxTXID, err := db.MaxLTX()
	if err != nil {
		return ltx.Pos{}, err
	}
	// CARLOS patch: a database resumed from a snapshot goes on from it.
	if resumed := db.resumedFrom(); resumed > maxTXID {
		return ltx.Pos{TXID: resumed}, nil
	}
	if minTXID == 0 {
		return ltx.Pos{}, nil // no replication yet
	}

	ltxPath := db.LTXPath(0, minTXID, maxTXID)
	f, err := os.Open(ltxPath)
	if err != nil {
		return ltx.Pos{}, NewLTXError("open", ltxPath, 0, uint64(minTXID), uint64(maxTXID), err)
	}
	defer func() { _ = f.Close() }()

	dec := ltx.NewDecoder(f)
	if err := dec.Verify(); err != nil {
		return ltx.Pos{}, NewLTXError("verify", ltxPath, 0, uint64(minTXID), uint64(maxTXID), fmt.Errorf("%w: %w", ErrLTXCorrupted, err))
	}

	pos := dec.PostApplyPos()
	db.pos.value = &pos

	return pos, nil
}

// invalidatePosCache clears the cached position so the next call to Pos()
// recomputes it from disk. Call this when L0 LTX files are deleted or
// when the L0 directory is cleared.
func (db *DB) invalidatePosCache() {
	db.pos.Lock()
	db.pos.value = nil
	db.pos.Unlock()
}

// Notify returns a channel that closes when the shadow WAL changes.
func (db *DB) Notify() <-chan struct{} {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return db.notify
}

// PageSize returns the page size of the underlying database.
// Only valid after database exists & Init() has successfully run.
func (db *DB) PageSize() int {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return db.pageSize
}

// RecordSuccessfulSync marks the current time as a successful sync.
// Used by heartbeat monitoring to determine if a ping should be sent.
func (db *DB) RecordSuccessfulSync() {
	db.lastSuccessfulSyncMu.Lock()
	defer db.lastSuccessfulSyncMu.Unlock()
	db.lastSuccessfulSyncAt = time.Now()
}

// LastSuccessfulSyncAt returns the time of the last successful sync.
func (db *DB) LastSuccessfulSyncAt() time.Time {
	db.lastSuccessfulSyncMu.RLock()
	defer db.lastSuccessfulSyncMu.RUnlock()
	return db.lastSuccessfulSyncAt
}

// SyncStatus represents the current replication state of the database.
type SyncStatus struct {
	LocalTXID  ltx.TXID
	RemoteTXID ltx.TXID
	InSync     bool
}

// SyncStatus returns the current replication status of the database, comparing
// the local transaction position against the remote replica position. The remote
// position is queried from the replica storage, so this method may perform I/O.
func (db *DB) SyncStatus(ctx context.Context) (SyncStatus, error) {
	if db.Replica == nil {
		return SyncStatus{}, fmt.Errorf("no replica configured")
	}

	localPos, err := db.Pos()
	if err != nil {
		return SyncStatus{}, fmt.Errorf("local position: %w", err)
	}

	remotePos, err := db.Replica.calcPos(ctx)
	if err != nil {
		return SyncStatus{}, fmt.Errorf("remote position: %w", err)
	}

	return SyncStatus{
		LocalTXID:  localPos.TXID,
		RemoteTXID: remotePos.TXID,
		InSync:     localPos.TXID > 0 && localPos.TXID == remotePos.TXID,
	}, nil
}

// SyncAndWait performs a full sync: WAL to LTX files, then LTX files to remote
// replica. Blocks until both stages complete.
func (db *DB) SyncAndWait(ctx context.Context) error {
	if db.Replica == nil {
		return fmt.Errorf("no replica configured")
	}

	if err := db.Sync(ctx); err != nil {
		return fmt.Errorf("db sync: %w", err)
	}
	if err := db.Replica.Sync(ctx); err != nil {
		return fmt.Errorf("replica sync: %w", err)
	}
	return nil
}

// EnsureExists restores the database from the configured replica if the local
// database file does not exist. If no backup is available, it returns nil and
// a fresh database will be created on Open(). Must be called before Open().
func (db *DB) EnsureExists(ctx context.Context) error {
	if db.Replica == nil {
		return fmt.Errorf("no replica configured")
	}
	if db.Replica.Client == nil {
		return fmt.Errorf("no replica client configured")
	}

	if _, err := os.Stat(db.Path()); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat database: %w", err)
	}

	if dir := filepath.Dir(db.Path()); dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("create parent directory: %w", err)
		}
	}

	opt := NewRestoreOptions()
	opt.OutputPath = db.Path()
	opt.IntegrityCheck = IntegrityCheckQuick

	if err := db.Replica.Restore(ctx, opt); err != nil {
		if errors.Is(err, ErrTxNotAvailable) || errors.Is(err, ErrNoSnapshots) {
			db.Logger.Debug("no backup found, will create fresh database")
			return nil
		}
		return fmt.Errorf("restore from backup: %w", err)
	}

	db.Logger.Info("database restored from backup", "path", db.Path())
	return nil
}

// Open initializes the background monitoring goroutine.
func (db *DB) Open() (err error) {
	db.mu.Lock()
	if db.opened {
		db.mu.Unlock()
		return nil // already open
	}
	// Recreate context for fresh start (handles reopen after close)
	db.ctx, db.cancel = context.WithCancel(context.Background())
	db.mu.Unlock()

	// Validate fields on database.
	if db.Replica == nil {
		return fmt.Errorf("replica required before opening database")
	}
	if db.Replica.Client == nil {
		return fmt.Errorf("replica client required before opening database")
	}
	if db.MinCheckpointPageN <= 0 {
		return fmt.Errorf("minimum checkpoint page count required")
	}

	// Clear old temporary files that my have been left from a crash.
	if err := removeTmpFiles(db.metaPath); err != nil {
		return fmt.Errorf("cannot remove tmp files: %w", err)
	}

	// Set the compactor client once before starting any goroutines.
	db.compactor.VerifyCompaction = db.VerifyCompaction
	db.compactor.RetentionEnabled = db.RetentionEnabled
	db.compactor.client = db.Replica.Client

	// Start monitoring SQLite database in a separate goroutine.
	if db.MonitorInterval > 0 {
		db.wg.Add(1)
		go func() { defer db.wg.Done(); db.monitor() }()
	}

	// Mark as opened only after successful initialization.
	db.mu.Lock()
	db.opened = true
	db.mu.Unlock()

	return nil
}

// Close flushes outstanding WAL writes to replicas, releases the read lock,
// and closes the database. If Done is set, closing it interrupts the shutdown
// sync retry loop and cancels any in-flight sync attempt.
func (db *DB) Close(ctx context.Context) (err error) {
	db.cancel()
	db.wg.Wait()

	db.execMu.Lock()
	defer db.execMu.Unlock()

	// carlos patch: a snapshot's encoder reads the files closed below, under
	// the read lock released below. None can start while execMu is held.
	db.stopSnapshots(errSnapshotClosed, func(*runningSnapshot) bool { return true })
	db.snapshots.wg.Wait()

	// Perform a final db sync, if initialized.
	if db.db != nil {
		if e := db.syncLocked(ctx); e != nil {
			err = e
		}
	}

	// Ensure replicas perform a final sync and stop replicating.
	if db.Replica != nil {
		if db.db != nil {
			if e := db.syncReplicaWithRetry(ctx); e != nil && err == nil {
				err = e
			}
		}
		db.Replica.Stop(true)
	}

	// Release the read lock to allow other applications to handle checkpointing.
	if db.rtx != nil {
		if e := db.releaseReadLock(); e != nil && err == nil {
			err = e
		}
	}

	db.mu.Lock()
	sqlDB, keeper := db.db, db.walKeeper
	f := db.f
	db.db, db.walKeeper = nil, nil
	db.f = nil
	db.opened = false
	db.rtx = nil
	db.mu.Unlock()

	if sqlDB != nil {
		if e := closeSQL(sqlDB, keeper); e != nil && err == nil {
			err = e
		}
	}

	if f != nil {
		if e := f.Close(); e != nil && err == nil {
			err = e
		}
	}

	return err
}

// syncReplicaWithRetry attempts to sync the replica with retry logic for shutdown.
// It retries until success, timeout, or context cancellation. If db.Done is non-nil,
// closing it cancels any in-flight sync attempt and exits the retry loop.
// If ShutdownSyncTimeout is 0, it performs a single sync attempt without retries.
func (db *DB) syncReplicaWithRetry(ctx context.Context) error {
	if db.Replica == nil {
		return nil
	}

	timeout := db.ShutdownSyncTimeout
	interval := db.ShutdownSyncInterval

	// If timeout is zero, just try once (no retry)
	if timeout == 0 {
		return db.Replica.Sync(ctx)
	}

	// Use default interval if not set
	if interval == 0 {
		interval = DefaultShutdownSyncInterval
	}

	// Create deadline context for total retry duration.
	deadlineCtx, deadlineCancel := context.WithTimeout(ctx, timeout)
	defer deadlineCancel()

	// If db.Done is set, derive a context that cancels when done is closed
	// so that in-flight Replica.Sync calls are interrupted immediately.
	syncCtx := deadlineCtx
	if db.Done != nil {
		var syncCancel context.CancelFunc
		syncCtx, syncCancel = context.WithCancel(deadlineCtx)
		go func() {
			select {
			case <-db.Done:
				syncCancel()
			case <-deadlineCtx.Done():
				syncCancel()
			}
		}()
	}

	var lastErr error
	attempt := 0
	startTime := time.Now()

	for {
		// Check if done is already closed before attempting sync
		if db.Done != nil {
			select {
			case <-db.Done:
				db.Logger.Warn("shutdown sync skipped, interrupted by signal",
					"attempts", attempt,
					"duration", time.Since(startTime))
				return fmt.Errorf("after %d attempts: %w", attempt, ErrShutdownInterrupted)
			default:
			}
		}

		attempt++

		// Try sync
		if err := db.Replica.Sync(syncCtx); err == nil {
			if attempt > 1 {
				db.Logger.Info("shutdown sync succeeded after retry",
					"attempts", attempt,
					"duration", time.Since(startTime))
			}
			return nil
		} else {
			lastErr = err
		}

		// Check if we should stop retrying (done signal or timeout)
		select {
		case <-deadlineCtx.Done():
			db.Logger.Error("shutdown sync failed after timeout",
				"attempts", attempt,
				"duration", time.Since(startTime),
				"error", lastErr)
			return fmt.Errorf("shutdown sync timeout after %d attempts: %w", attempt, lastErr)
		case <-db.Done:
			db.Logger.Warn("shutdown sync interrupted by signal",
				"attempts", attempt,
				"duration", time.Since(startTime),
				"error", lastErr)
			return fmt.Errorf("after %d attempts: %w", attempt, ErrShutdownInterrupted)
		default:
		}

		// Log retry with hint about second signal if interruptible
		if db.Done != nil {
			db.Logger.Warn("shutdown sync failed, retrying (press Ctrl+C again to skip)",
				"attempts", attempt,
				"error", lastErr,
				"elapsed", time.Since(startTime),
				"remaining", time.Until(startTime.Add(timeout)))
		} else {
			db.Logger.Warn("shutdown sync failed, retrying",
				"attempts", attempt,
				"error", lastErr,
				"elapsed", time.Since(startTime),
				"remaining", time.Until(startTime.Add(timeout)))
		}

		// Wait before retry, but also listen for done signal
		select {
		case <-time.After(interval):
		case <-deadlineCtx.Done():
			return fmt.Errorf("shutdown sync timeout after %d attempts: %w", attempt, lastErr)
		case <-db.Done:
			db.Logger.Warn("shutdown sync interrupted by signal",
				"attempts", attempt,
				"duration", time.Since(startTime))
			return fmt.Errorf("after %d attempts: %w", attempt, ErrShutdownInterrupted)
		}
	}
}

// setPersistWAL sets the PERSIST_WAL file control, which keeps SQLite from
// removing the WAL file when the last connection closes. It holds for one
// connection alone, so that one is kept out of the pool, and closeSQL closes
// it last (carlos #2140): without a WAL to pin, the next start takes a full
// image.
func (db *DB) setPersistWAL(ctx context.Context) error {
	conn, err := db.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("get connection: %w", err)
	}

	if err := conn.Raw(func(driverConn interface{}) error {
		fc, ok := driverConn.(sqlite.FileControl)
		if !ok {
			return fmt.Errorf("driver does not implement FileControl")
		}

		_, err := fc.FileControlPersistWAL("main", 1)
		if err != nil {
			return fmt.Errorf("FileControlPersistWAL: %w", err)
		}

		return nil
	}); err != nil {
		_ = conn.Close()
		return err
	}
	db.walKeeper = conn
	return nil
}

// closeSQL closes the pool and then the connection that keeps the WAL.
func closeSQL(pool *sql.DB, keeper *sql.Conn) error {
	err := pool.Close()
	if keeper != nil {
		if e := keeper.Close(); e != nil && err == nil {
			err = e
		}
	}
	return err
}

// init initializes the connection to the database.
// Skipped if already initialized or if the database file does not exist.
func (db *DB) init(ctx context.Context) (err error) {
	// Exit if already initialized.
	if db.db != nil {
		return nil
	}

	// Exit if no database file exists.
	fi, err := os.Stat(db.path)
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	db.fileInfo = fi

	// Obtain permissions for parent directory.
	if fi, err = os.Stat(filepath.Dir(db.path)); err != nil {
		return err
	}
	db.dirInfo = fi

	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(%d)&_pragma=wal_autocheckpoint(0)",
		db.path, db.BusyTimeout.Milliseconds())

	if db.db, err = sql.Open("sqlite", dsn); err != nil {
		return err
	}

	// Ensure database is closed if init fails.
	// Initialization can retry on next sync.
	// carlos #2140: from here on, not only once the file below is open.
	defer func() {
		if err != nil {
			_ = db.releaseReadLock()
			_ = closeSQL(db.db, db.walKeeper)
			if db.f != nil {
				_ = db.f.Close()
			}
			db.db, db.f, db.walKeeper = nil, nil, nil
		}
	}()

	// Set PERSIST_WAL to prevent WAL file removal when database connections close.
	if err := db.setPersistWAL(ctx); err != nil {
		return fmt.Errorf("set PERSIST_WAL: %w", err)
	}

	// Open long-running database file descriptor. Required for non-OFD locks.
	if db.f, err = os.Open(db.path); err != nil {
		return fmt.Errorf("open db file descriptor: %w", err)
	}

	// Enable WAL and ensure it is set. New mode should be returned on success:
	// https://www.sqlite.org/pragma.html#pragma_journal_mode
	var mode string
	if err := db.db.QueryRowContext(ctx, `PRAGMA journal_mode = wal;`).Scan(&mode); err != nil {
		return err
	} else if mode != "wal" {
		return fmt.Errorf("enable wal failed, mode=%q", mode)
	}

	// Create a table to force writes to the WAL when empty.
	// There should only ever be one row with id=1.
	if _, err := db.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS _litestream_seq (id INTEGER PRIMARY KEY, seq INTEGER);`); err != nil {
		return fmt.Errorf("create _litestream_seq table: %w", err)
	}

	// Create a lock table to force write locks during sync.
	// The sync write transaction always rolls back so no data should be in this table.
	if _, err := db.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS _litestream_lock (id INTEGER);`); err != nil {
		return fmt.Errorf("create _litestream_lock table: %w", err)
	}

	// carlos #2140: a connection takes part in closing the WAL only once it
	// has read the database.
	var n int
	if err := db.walKeeper.QueryRowContext(ctx, `SELECT COUNT(1) FROM _litestream_seq;`).Scan(&n); err != nil {
		return fmt.Errorf("open the wal: %w", err)
	}

	// Start a long-running read transaction to prevent other transactions
	// from checkpointing.
	if err := db.acquireReadLock(ctx); err != nil {
		return fmt.Errorf("acquire read lock: %w", err)
	}

	// Read page size.
	if err := db.db.QueryRowContext(ctx, `PRAGMA page_size;`).Scan(&db.pageSize); err != nil {
		return fmt.Errorf("read page size: %w", err)
	} else if db.pageSize <= 0 {
		return fmt.Errorf("invalid db page size: %d", db.pageSize)
	}

	// Ensure meta directory structure exists.
	if err := internal.MkdirAll(db.metaPath, db.dirInfo); err != nil {
		return err
	}

	// Ensure WAL has at least one frame in it.
	if err := db.ensureWALExists(ctx); err != nil {
		return fmt.Errorf("ensure wal exists: %w", err)
	}

	// Check if database is behind replica (issue #781).
	// This must happen before replica.Start() to detect restore scenarios.
	if db.Replica != nil {
		if err := db.checkDatabaseBehindReplica(ctx); err != nil {
			return fmt.Errorf("check database behind replica: %w", err)
		}
	}

	// If we have an existing replication files, ensure the headers match.
	// if err := db.verifyHeadersMatch(); err != nil {
	// 	return fmt.Errorf("cannot determine last wal position: %w", err)
	// }

	// TODO(gen): Generate diff of current LTX snapshot and save as next LTX file.

	// Start replication.
	if db.Replica != nil {
		db.Replica.Start(db.ctx)
	}

	return nil
}

/*
// verifyHeadersMatch returns an error if
func (db *DB) verifyHeadersMatch() error {
	pos, err := db.Pos()
	if err != nil {
		return false, fmt.Errorf("cannot determine position: %w", err)
	} else if pos.TXID == 0 {
		return true, nil // no replication performed yet
	}

	hdr0, err := readWALHeader(db.WALPath())
	if os.IsNotExist(err) {
		return false, fmt.Errorf("no wal: %w", err)
	} else if err != nil {
		return false, fmt.Errorf("read wal header: %w", err)
	}
	salt1 := binary.BigEndian.Uint32(hdr0[16:])
	salt2 := binary.BigEndian.Uint32(hdr0[20:])

	ltxPath := db.LTXPath(0, pos.TXID, pos.TXID)
	f, err := os.Open(ltxPath)
	if err != nil {
		return false, fmt.Errorf("open ltx path: %w", err)
	}
	defer func() { _ = f.Close() }()

	dec := ltx.NewDecoder(f)
	if err := dec.DecodeHeader(); err != nil {
		return false, fmt.Errorf("decode ltx header: %w", err)
	}
	hdr1 := dec.Header()
	if salt1 != hdr1.WALSalt1 || salt2 != hdr1.WALSalt2 {
		db.Logger.Log(internal.LevelTrace, "salt mismatch",
			"path", ltxPath,
			"wal", [2]uint32{salt1, salt2},
			"ltx", [2]uint32{hdr1.WALSalt1, hdr1.WALSalt2})
		return false, nil
	}
	return true, nil
}
*/

// acquireReadLock begins a read transaction on the database to prevent checkpointing.
func (db *DB) acquireReadLock(ctx context.Context) error {
	if db.rtx != nil {
		return nil
	}
	tx, err := db.beginRead(ctx)
	if err != nil {
		return err
	}

	// Track transaction so we can release it later before checkpoint.
	db.rtx = tx
	return nil
}

// beginRead starts a long-running read transaction, the kind rtx is.
//
// CARLOS patch (#1443), upstream's fix from litestream 0.5.18: the
// transaction outlives this call, and database/sql rolls it back when
// its BeginTx context is cancelled, so detach it from the caller's
// context. Under a caller's short context (a Sync or SyncAndWait whose
// checkpoint re-takes this lock) the WAL was left unpinned.
func (db *DB) beginRead(ctx context.Context) (*sql.Tx, error) {
	tx, err := db.db.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return nil, err
	}

	// Execute read query to obtain read lock.
	if _, err := tx.ExecContext(ctx, `SELECT COUNT(1) FROM _litestream_seq;`); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

// renewReadLock moves the read lock to the WAL's current end, so that a
// checkpoint can backfill up to there. The new one begins before the old one
// ends, so the WAL is pinned throughout (carlos #2140).
func (db *DB) renewReadLock(ctx context.Context) error {
	tx, err := db.beginRead(ctx)
	if err != nil {
		return err
	}
	old := db.rtx
	db.rtx = tx
	db.snapshots.moved.Add(1)
	return rollback(old)
}

// lockWrites starts a transaction that holds SQLite's write lock, so that
// nothing can commit until it is rolled back. It writes nothing. It must not
// end with ctx: what runs under it relies on it to the end (carlos #2140).
func (db *DB) lockWrites(ctx context.Context) (*sql.Tx, error) {
	tx, err := db.db.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}

	// Insert into the lock table to promote to a write tx. The lock table
	// insert will never actually occur because our tx will be rolled back,
	// however, it will ensure our tx grabs the write lock. Unfortunately,
	// we can't call "BEGIN IMMEDIATE" as we are already in a transaction.
	if _, err := tx.ExecContext(ctx, `INSERT INTO _litestream_lock (id) VALUES (1);`); err != nil {
		_ = rollback(tx)
		return nil, fmt.Errorf("_litestream_lock: %w", err)
	}
	return tx, nil
}

// releaseReadLock rolls back the long-running read transaction.
func (db *DB) releaseReadLock() error {
	db.allCopied = false

	// Ignore if we do not have a read lock.
	if db.rtx == nil {
		return nil
	}

	// Rollback & clear read transaction.
	// Use rollback() helper to suppress "already rolled back" errors that can
	// occur during shutdown when concurrent checkpoint and close operations
	// both attempt to release the read lock. See issue #934.
	err := rollback(db.rtx)
	db.rtx = nil
	db.snapshots.moved.Add(1)
	return err
}

// Sync copies pending data from the WAL to the shadow WAL.
func (db *DB) Sync(ctx context.Context) (err error) {
	db.execMu.Lock()
	defer db.execMu.Unlock()
	db.beginSyncDiag(diagOpSync)
	defer func() { db.finishSyncDiag(err) }()

	return db.syncLocked(ctx)
}

func (db *DB) syncLocked(ctx context.Context) (err error) {
	// Track total sync metrics.
	t := time.Now()
	defer func() {
		db.syncNCounter.Inc()
		if err != nil {
			db.syncErrorNCounter.Inc()
		}
		db.syncSecondsCounter.Add(float64(time.Since(t).Seconds()))
	}()

	// carlos patch: before this sync writes a copy of what is new in the WAL.
	db.stopSnapshotsIfWALGrew()

	exec, err := db.newSyncExecutor(ctx)
	if err != nil {
		return err
	} else if exec == nil {
		db.Logger.Debug("sync: no database found")
		return nil
	}
	defer db.applySyncExecutor(exec, true)

	// Ensure WAL has at least one frame in it.
	db.setSyncDiagPhase(diagPhaseEnsureWAL, func(s *diagState) {
		s.lastSyncedWALOffset = exec.state.lastSyncedWALOffset
	})
	if err := db.ensureWALExists(ctx); err != nil {
		return fmt.Errorf("ensure wal exists: %w", err)
	}

	db.setSyncDiagPhase(diagPhaseVerifyAndSync)
	result, err := db.verifyAndSyncWithExecutor(ctx, false, exec)
	if err != nil {
		return err
	}
	exec.applySyncResult(result)

	// Track that data was synced for time-based checkpoint decisions.
	if result.synced {
		exec.state.syncedSinceCheckpoint = true
	}

	db.setSyncDiagPhase(diagPhaseCheckpointIfNeeded, func(s *diagState) {
		s.lastSyncedWALOffset = exec.state.lastSyncedWALOffset
	})
	if err := db.checkpointIfNeeded(ctx, exec, result.origWALSize, result.newWALSize); err != nil {
		return fmt.Errorf("checkpoint: %w", err)
	}

	db.setSyncDiagPhase(diagPhaseUpdateMetrics, func(s *diagState) {
		s.lastSyncedWALOffset = exec.state.lastSyncedWALOffset
	})

	// Compute current index and total shadow WAL size.
	db.txIDGauge.Set(float64(exec.pos.TXID))

	// Update file size metrics.
	if fi, err := os.Stat(db.path); err == nil {
		db.dbSizeGauge.Set(float64(fi.Size()))
	}
	db.walSizeGauge.Set(float64(exec.state.lastSyncedWALOffset))

	return nil
}

func (db *DB) verifyAndSync(ctx context.Context, checkpointing bool, state *syncState) (syncResult, error) {
	pos, err := db.Pos()
	if err != nil {
		return syncResult{}, fmt.Errorf("pos: %w", err)
	}

	return db.verifyAndSyncWithExecutor(ctx, checkpointing, &syncExecutor{
		state: *state,
		pos:   pos,
	})
}

func (db *DB) verifyAndSyncWithExecutor(ctx context.Context, checkpointing bool, exec *syncExecutor) (syncResult, error) {
	// Use the last synced WAL offset as the logical size for checkpoint decisions.
	// This avoids using file size which may include stale frames with old salt
	// values after a checkpoint. See issue #997.
	origWALSize := exec.state.lastSyncedWALOffset
	if origWALSize == 0 {
		// First sync - use file size as fallback
		var err error
		origWALSize, err = db.walFileSize()
		if err != nil {
			return syncResult{}, fmt.Errorf("stat wal before sync: %w", err)
		}
	}

	// Verify our last sync matches the current state of the WAL.
	// This ensures that the last sync position of the real WAL hasn't
	// been overwritten by another process.
	db.setSyncDiagPhase(diagPhaseVerify)
	info, err := db.verifyWithExecutor(ctx, exec)
	if err != nil {
		return syncResult{}, fmt.Errorf("cannot verify wal state: %w", err)
	}
	if err := db.step("verified"); err != nil {
		return syncResult{}, err
	}

	result, err := db.sync(ctx, checkpointing, exec, info)
	if err != nil {
		return syncResult{}, fmt.Errorf("sync: %w", err)
	}

	result.origWALSize = origWALSize
	return result, nil
}

// checkpointIfNeeded performs a checkpoint based on configured thresholds.
// Checks thresholds in priority order: TruncatePageN → MinCheckpointPageN → CheckpointInterval.
//
// TruncatePageN uses TRUNCATE mode (blocking), others use PASSIVE mode (non-blocking).
//
// Time-based checkpoints only trigger if exec.state.syncedSinceCheckpoint is true, indicating
// that data has been synced since the last checkpoint. This prevents creating unnecessary
// LTX files when the only WAL data is from internal bookkeeping (like _litestream_seq
// updates from previous checkpoints). See issue #896.
func (db *DB) checkpointIfNeeded(ctx context.Context, exec *syncExecutor, origWALSize, newWALSize int64) error {
	if db.pageSize == 0 {
		return nil
	}

	// Priority 1: Emergency truncate checkpoint (TRUNCATE mode, blocking)
	// This prevents unbounded WAL growth from long-lived read transactions.
	if db.TruncatePageN > 0 && origWALSize >= calcWALSize(uint32(db.pageSize), uint32(db.TruncatePageN)) {
		db.Logger.Info("forcing truncate checkpoint",
			"wal_size", origWALSize,
			"threshold", calcWALSize(uint32(db.pageSize), uint32(db.TruncatePageN)))
		return db.checkpointWithExecutor(ctx, CheckpointModeTruncate, exec)
	}

	// Priority 2: Regular checkpoint at min threshold (PASSIVE mode, non-blocking)
	if newWALSize >= calcWALSize(uint32(db.pageSize), uint32(db.MinCheckpointPageN)) {
		if err := db.checkpointWithExecutor(ctx, CheckpointModePassive, exec); err != nil {
			// PASSIVE checkpoints can fail with SQLITE_BUSY when database is locked.
			// This is expected behavior and not an error - just log and continue.
			if isSQLiteBusyError(err) {
				db.Logger.Log(ctx, internal.LevelTrace, "passive checkpoint skipped", "reason", "database busy")
				return nil
			}
			return err
		}
		return nil
	}

	// Priority 3: Time-based checkpoint (PASSIVE mode, non-blocking)
	// Only trigger if there have been actual changes synced since the last
	// checkpoint. This prevents creating unnecessary LTX files when the only
	// WAL data is from internal bookkeeping (like _litestream_seq updates).
	if db.CheckpointInterval > 0 && exec.state.syncedSinceCheckpoint {
		// Get database file modification time
		fi, err := db.f.Stat()
		if err != nil {
			return fmt.Errorf("stat database: %w", err)
		}

		// Only checkpoint if enough time has passed and WAL has data
		if time.Since(fi.ModTime()) > db.CheckpointInterval && newWALSize > calcWALSize(uint32(db.pageSize), 1) {
			if err := db.checkpointWithExecutor(ctx, CheckpointModePassive, exec); err != nil {
				// PASSIVE checkpoints can fail with SQLITE_BUSY when database is locked.
				// This is expected behavior and not an error - just log and continue.
				if isSQLiteBusyError(err) {
					db.Logger.Log(ctx, internal.LevelTrace, "passive checkpoint skipped", "reason", "database busy")
					return nil
				}
				return err
			}
			return nil
		}
	}

	return nil
}

// isSQLiteBusyError returns true if the error is an SQLITE_BUSY error.
func isSQLiteBusyError(err error) bool {
	if err == nil {
		return false
	}
	// Check for "database is locked" or "SQLITE_BUSY" in error message
	errStr := err.Error()
	return strings.Contains(errStr, "database is locked") ||
		strings.Contains(errStr, "SQLITE_BUSY")
}

// isDiskFullError returns true if the error indicates disk space issues.
// This includes "no space left on device" (ENOSPC) and "disk quota exceeded" (EDQUOT).
func isDiskFullError(err error) bool {
	if err == nil {
		return false
	}
	errStr := strings.ToLower(err.Error())
	return strings.Contains(errStr, "no space left on device") ||
		strings.Contains(errStr, "disk quota exceeded") ||
		strings.Contains(errStr, "enospc") ||
		strings.Contains(errStr, "edquot")
}

// walFileSize returns the size of the WAL file in bytes.
func (db *DB) walFileSize() (int64, error) {
	fi, err := os.Stat(db.WALPath())
	if os.IsNotExist(err) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

// calcWALSize returns the size of the WAL for a given page size & count.
// Casts to int64 before multiplication to prevent uint32 overflow with large page sizes.
func calcWALSize(pageSize uint32, pageN uint32) int64 {
	return int64(WALHeaderSize) + (int64(WALFrameHeaderSize+pageSize) * int64(pageN))
}

// ensureWALExists checks that the real WAL exists and has a header.
func (db *DB) ensureWALExists(ctx context.Context) (err error) {
	// Exit early if WAL header exists.
	if fi, err := os.Stat(db.WALPath()); err == nil && fi.Size() >= WALHeaderSize {
		return nil
	}

	// Otherwise create transaction that updates the internal litestream table.
	_, err = db.db.ExecContext(ctx, `INSERT INTO _litestream_seq (id, seq) VALUES (1, 1) ON CONFLICT (id) DO UPDATE SET seq = seq + 1`)
	return err
}

// checkDatabaseBehindReplica detects when a database has been restored to an
// earlier state and the replica has a higher TXID. This handles issue #781.
//
// If detected, it clears local L0 files and fetches the latest L0 LTX file
// from the replica to establish a baseline. The next DB.sync() will detect
// the mismatch and trigger a snapshot at the current database state.
func (db *DB) checkDatabaseBehindReplica(ctx context.Context) error {
	// CARLOS patch (upstream's fix from litestream 0.5.21): check both L0 and
	// L9. A snapshot is written from the local position, so a box lost before
	// its L0 uploads leaves it ahead of them, and whatever is then numbered on
	// from L0 is hidden under it.
	replicaInfo, headLevel, snapshot, err := db.Replica.remoteHead(ctx)
	if err != nil {
		return fmt.Errorf("get replica position: %w", err)
	}
	if err := db.loadResumePoint(snapshot); err != nil {
		return fmt.Errorf("resume point: %w", err)
	}

	// Get database position from local L0 files
	dbPos, err := db.Pos()
	if err != nil {
		return fmt.Errorf("get database position: %w", err)
	}

	if replicaInfo.MaxTXID == 0 {
		return nil // No remote replica data yet
	}

	// Check if database is behind replica
	if dbPos.TXID >= replicaInfo.MaxTXID {
		return nil // Database is ahead or equal
	}

	db.Logger.Info("detected database behind replica",
		"db_txid", dbPos.TXID,
		"replica_txid", replicaInfo.MaxTXID,
		"replica_level", headLevel)

	// carlos #2140: the replica's file is not this WAL's.
	db.allCopied = false

	// Clear local L0 files
	if err := db.emptyL0(); err != nil {
		return err
	}

	// CARLOS patch: upstream fetches the snapshot here to number on from it.
	// Only its number is needed, since what follows it is a full image
	// (verifyWithExecutor), and a second copy of the database on disk could
	// leave no room for that image.
	if headLevel == SnapshotLevel {
		if err := db.SetResumePoint(replicaInfo.MaxTXID); err != nil {
			return fmt.Errorf("note the snapshot to resume from: %w", err)
		}
		db.invalidatePosCache()
		db.Logger.Info("resuming from the replica's newest snapshot", "max_txid", replicaInfo.MaxTXID)
		return nil
	}

	// Fetch the head file from replica
	minTXID, maxTXID := replicaInfo.MinTXID, replicaInfo.MaxTXID
	reader, err := db.Replica.Client.OpenLTXFile(ctx, 0, minTXID, maxTXID, 0, 0)
	if err != nil {
		return fmt.Errorf("open remote head file: %w", err)
	}
	defer func() { _ = reader.Close() }()

	// Write to temp file and atomically rename
	localPath := db.LTXPath(0, minTXID, maxTXID)
	tmpPath := localPath + ".tmp"

	tmpFile, err := os.Create(tmpPath)
	if err != nil {
		return fmt.Errorf("create temp L0 file: %w", err)
	}
	defer func() { _ = os.Remove(tmpPath) }() // Clean up temp file on error

	if _, err := io.Copy(tmpFile, reader); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("copy L0 file: %w", err)
	}

	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("sync L0 file: %w", err)
	}

	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close L0 file: %w", err)
	}

	// Atomically rename temp file to final path
	if err := os.Rename(tmpPath, localPath); err != nil {
		return fmt.Errorf("rename L0 file: %w", err)
	}
	db.invalidatePosCache()

	db.Logger.Info("fetched replica head file",
		"min_txid", minTXID,
		"max_txid", maxTXID,
		"ltx_level", headLevel)

	return nil
}

// resumePrefix begins the name of an empty file in the local L0 directory.
// The rest is the TXID of the snapshot this database resumed from
// (checkDatabaseBehindReplica). It is there until something newer is
// uploaded. CARLOS patch.
const resumePrefix = "resume-"

func (db *DB) resumePath(txid ltx.TXID) string {
	return filepath.Join(db.LTXLevelDir(0), resumePrefix+txid.String())
}

// resumedFrom is the TXID of the snapshot this database resumed from, or 0.
func (db *DB) resumedFrom() ltx.TXID { return ltx.TXID(db.resumed.Load()) }

// loadResumePoint takes up the marker a start before this one left. Its name
// proves nothing by itself, since the app can write there: it counts only up
// to snapshot, the newest one the replica holds, which is what covers every
// transaction up to it. A lower number than the replica's or the local files'
// never lowers a position (Pos, Replica.calcPos). Past the snapshot, nothing
// says what the local files follow, so they go, and the start goes on from
// the replica's head as one with no local files does.
func (db *DB) loadResumePoint(snapshot ltx.TXID) error {
	marker, err := db.resumeMarker()
	if err != nil {
		return err
	}
	if marker > snapshot {
		db.Logger.Warn("resume marker past the replica's newest snapshot, starting without the local LTX files", "marker", marker, "snapshot", snapshot)
		db.allCopied = false
		return db.emptyL0()
	}
	db.resumed.Store(uint64(marker))
	db.invalidatePosCache()
	return nil
}

// emptyL0 empties the local L0 directory, a marker included.
func (db *DB) emptyL0() error {
	l0Dir := db.LTXLevelDir(0)
	if err := os.RemoveAll(l0Dir); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove L0 directory: %w", err)
	}
	db.resumed.Store(0)
	db.invalidatePosCache()
	if err := internal.MkdirAll(l0Dir, db.dirInfo); err != nil {
		return fmt.Errorf("recreate L0 directory: %w", err)
	}
	return nil
}

// resumeMarker is the highest marker in the local L0 directory, or 0.
func (db *DB) resumeMarker() (ltx.TXID, error) {
	ents, err := os.ReadDir(db.LTXLevelDir(0))
	if err != nil && !os.IsNotExist(err) {
		return 0, err
	}
	var resumed ltx.TXID
	for _, ent := range ents {
		if name, ok := strings.CutPrefix(ent.Name(), resumePrefix); ok {
			if txid, err := ltx.ParseTXID(name); err == nil && txid > resumed {
				resumed = txid
			}
		}
	}
	return resumed, nil
}

// SetResumePoint notes the snapshot at txid. Callers empty the directory
// first, so a name that is taken is not this database's: the create is
// exclusive, and follows no link.
func (db *DB) SetResumePoint(txid ltx.TXID) error {
	f, err := os.OpenFile(db.resumePath(txid), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	db.resumed.Store(uint64(txid))
	db.invalidatePosCache()
	return nil
}

// clearResumePoint forgets the snapshot at txid once the transaction after
// it is uploaded.
func (db *DB) clearResumePoint(txid ltx.TXID) {
	if txid == 0 || !db.resumed.CompareAndSwap(uint64(txid), 0) {
		return // every other upload
	}
	db.invalidatePosCache()
	if err := os.Remove(db.resumePath(txid)); err != nil && !os.IsNotExist(err) {
		db.Logger.Warn("resume point not removed", "txid", txid, "error", err)
	}
}

// verify ensures the current LTX state matches where it left off from
// the real WAL. Check info.ok if verification was successful.
func (db *DB) verify(ctx context.Context, state *syncState) (info syncInfo, err error) {
	pos, err := db.Pos()
	if err != nil {
		return info, fmt.Errorf("pos: %w", err)
	}

	return db.verifyWithExecutor(ctx, &syncExecutor{
		state: *state,
		pos:   pos,
	})
}

func (db *DB) verifyWithExecutor(ctx context.Context, exec *syncExecutor) (info syncInfo, err error) {
	frameSize := int64(db.pageSize + WALFrameHeaderSize)
	info.snapshotting = true

	hdr, err := readWALHeader(db.WALPath())
	if err != nil {
		return info, fmt.Errorf("cannot read wal header: %w", err)
	}
	salt1 := binary.BigEndian.Uint32(hdr[16:])
	salt2 := binary.BigEndian.Uint32(hdr[20:])

	// carlos #1786: a full image reads the database file and the whole
	// current WAL, from its header, under the WAL's current salts.
	full := func(reason string) (syncInfo, error) {
		return syncInfo{offset: WALHeaderSize, salt1: salt1, salt2: salt2, snapshotting: true, reason: reason}, nil
	}
	if exec.pos.TXID == 0 {
		return full("") // first sync
	}
	// After the snapshot a database resumed from there is no local file to
	// go on from, so what follows it is a full image too.
	if db.fullNextSync.Load() || exec.pos.TXID == db.resumedFrom() {
		return full("continuity not proven, full image")
	}

	// Determine last WAL offset we save from.
	ltxPath := db.LTXPath(0, exec.pos.TXID, exec.pos.TXID)
	ltxFile, err := os.Open(ltxPath)
	if err != nil {
		return info, NewLTXError("open", ltxPath, 0, uint64(exec.pos.TXID), uint64(exec.pos.TXID), err)
	}
	defer func() { _ = ltxFile.Close() }()

	dec := ltx.NewDecoder(ltxFile)
	if err := dec.DecodeHeader(); err != nil {
		// Decode failure indicates corruption
		ltxErr := NewLTXError("decode", ltxPath, 0, uint64(exec.pos.TXID), uint64(exec.pos.TXID), fmt.Errorf("%w: %w", ErrLTXCorrupted, err))
		return info, ltxErr
	}
	info.offset = dec.Header().WALOffset + dec.Header().WALSize
	info.salt1 = dec.Header().WALSalt1
	info.salt2 = dec.Header().WALSalt2

	// carlos #2140: another WAL than the last LTX file's. Whether anything
	// was lost with that one is not to be seen in this one; only allCopied
	// can say. Its new size says nothing either: a checkpoint, or a
	// journal_size_limit, may have cut it.
	if salt1 != info.salt1 || salt2 != info.salt2 {
		if !db.allCopied || db.damaged == [2]uint32{info.salt1, info.salt2} {
			return full("wal restarted, and frames may have been lost with it")
		}
		db.Logger.Log(ctx, internal.LevelTrace, "wal restarted",
			"salt1", salt1,
			"salt2", salt2)
		return syncInfo{offset: WALHeaderSize, salt1: salt1, salt2: salt2, restarted: true}, nil
	}

	// If LTX WAL offset is larger than real WAL then the WAL has been truncated.
	if fi, err := os.Stat(db.WALPath()); err != nil {
		return info, fmt.Errorf("open wal file: %w", err)
	} else if info.offset > fi.Size() {
		return full("wal truncated by another process")
	}

	// Handle edge case where we're at WAL header (WALOffset=32, WALSize=0).
	// This can happen when an LTX file represents a state at the beginning of the WAL
	// with no frames written yet. We must check this before computing prevWALOffset
	// to avoid underflow (32 - 4120 = -4088).
	// See: https://github.com/benbjohnson/litestream/issues/900
	if info.offset == WALHeaderSize {
		info.snapshotting = false
		return info, nil
	}

	// If offset is at the beginning of the first page, we can't check for previous page.
	prevWALOffset := info.offset - frameSize
	db.Logger.Debug("verify", "prevWALOffset", prevWALOffset)

	if prevWALOffset == WALHeaderSize {
		info.snapshotting = false
		return info, nil
	} else if prevWALOffset < WALHeaderSize {
		return info, fmt.Errorf("prev WAL offset is less than the header size: %d", prevWALOffset)
	}

	// carlos #2140: the copy just before this one did what follows, under the
	// same rtx, and this one holds the write lock: the last LTX file can be
	// large, and nothing can commit while it is decoded.
	if exec.verified && db.allCopied {
		info.snapshotting = false
		return info, nil
	}

	if err := db.step("wal size read"); err != nil {
		return info, err
	}

	// If we can't verify the last page is in the last LTX file, then we need to snapshot.
	lastPageMatch, err := db.lastPageMatch(ctx, dec, prevWALOffset, frameSize)
	if err != nil {
		return info, fmt.Errorf("last page match: %w", err)
	} else if !lastPageMatch {
		return full("last page does not exist in last ltx file, wal overwritten by another process")
	}

	db.Logger.Debug("verify.2", "lastPageMatch", lastPageMatch)

	info.snapshotting = false

	return info, nil
}

// lastPageMatch checks if the last page read in the WAL exists in the last LTX file.
func (db *DB) lastPageMatch(ctx context.Context, dec *ltx.Decoder, prevWALOffset, frameSize int64) (bool, error) {
	if prevWALOffset <= WALHeaderSize {
		return false, nil
	}

	frame, err := readWALFileAt(db.WALPath(), prevWALOffset, frameSize)
	if err != nil {
		return false, fmt.Errorf("cannot read last synced wal page: %w", err)
	}
	pgno := binary.BigEndian.Uint32(frame[0:])
	fsalt1 := binary.BigEndian.Uint32(frame[8:])
	fsalt2 := binary.BigEndian.Uint32(frame[12:])
	data := frame[WALFrameHeaderSize:]

	if fsalt1 != dec.Header().WALSalt1 || fsalt2 != dec.Header().WALSalt2 {
		return false, nil
	}

	// Verify that the last page in the WAL exists in the last LTX file.
	buf := make([]byte, dec.Header().PageSize)
	for {
		if err := ctx.Err(); err != nil {
			return false, err // carlos #2144: the file can be large
		}
		var hdr ltx.PageHeader
		if err := dec.DecodePage(&hdr, buf); errors.Is(err, io.EOF) {
			return false, nil // page not found in LTX file
		} else if err != nil {
			return false, fmt.Errorf("decode ltx page: %w", err)
		}

		if pgno != hdr.Pgno {
			continue // page number doesn't match
		}
		if !bytes.Equal(data, buf) {
			continue // page data doesn't match
		}
		return true, nil // Page matches
	}
}

type syncInfo struct {
	offset       int64 // end of the previous LTX read
	salt1        uint32
	salt2        uint32
	snapshotting bool   // if true, a full snapshot is required
	reason       string // reason for snapshot
	restarted    bool   // carlos #2140: the WAL is a later one than the last LTX file's
}

type syncResult struct {
	origWALSize int64
	newWALSize  int64
	synced      bool
	pos         *ltx.Pos
	l0FileInfo  *ltx.FileInfo
}

func (db *DB) applySyncResult(state *syncState, result syncResult) {
	state.lastSyncedWALOffset = result.newWALSize
	if result.pos != nil {
		db.pos.Lock()
		db.pos.value = result.pos
		db.pos.Unlock()
	}
	if result.l0FileInfo != nil {
		db.maxLTXFileInfos.Lock()
		db.maxLTXFileInfos.m[0] = result.l0FileInfo
		db.maxLTXFileInfos.Unlock()
	}
}

func (db *DB) newSyncExecutor(ctx context.Context) (*syncExecutor, error) {
	db.mu.Lock()
	defer db.mu.Unlock()

	if err := db.init(ctx); err != nil {
		return nil, err
	} else if db.db == nil {
		return nil, nil
	}

	// carlos #2140: a checkpoint that could not take the read lock again
	// left none, and nothing below is safe without it.
	if err := db.acquireReadLock(ctx); err != nil {
		return nil, fmt.Errorf("acquire read lock: %w", err)
	}

	pos, err := db.Pos()
	if err != nil {
		return nil, fmt.Errorf("pos: %w", err)
	}

	return &syncExecutor{
		state: db.syncState,
		pos:   pos,
	}, nil
}

func (db *DB) applySyncExecutor(exec *syncExecutor, notify bool) {
	if exec == nil {
		return
	}

	db.mu.Lock()
	db.syncState = exec.state
	if notify && exec.synced {
		close(db.notify)
		db.notify = make(chan struct{})
	}
	db.mu.Unlock()

	// Only publish the position if this executor advanced it. Republishing
	// the snapshot taken at executor start would clobber concurrent cache
	// invalidation (e.g. ResetLocalState) with a stale position.
	if exec.posChanged {
		db.pos.Lock()
		pos := exec.pos
		db.pos.value = &pos
		db.pos.Unlock()
	}

	if exec.l0FileInfo != nil {
		db.maxLTXFileInfos.Lock()
		info := *exec.l0FileInfo
		db.maxLTXFileInfos.m[0] = &info
		db.maxLTXFileInfos.Unlock()
	}
}

func (exec *syncExecutor) applySyncResult(result syncResult) {
	exec.state.lastSyncedWALOffset = result.newWALSize
	if result.pos != nil {
		exec.pos = *result.pos
		exec.posChanged = true
	}
	if result.l0FileInfo != nil {
		info := *result.l0FileInfo
		exec.l0FileInfo = &info
	}
	exec.synced = exec.synced || result.synced
}

// sync copies pending bytes from the real WAL to LTX.
// Returns synced=true if an LTX file was created (i.e., there were new pages to sync).
func (db *DB) sync(ctx context.Context, checkpointing bool, exec *syncExecutor, info syncInfo) (result syncResult, err error) {
	result.newWALSize = exec.state.lastSyncedWALOffset

	// Determine the next sequential transaction ID.
	txID := exec.pos.TXID + 1
	db.setSyncDiagPhase(diagPhaseSyncOpenLTX,
		func(s *diagState) {
			s.txID = txID
			s.snapshotting = info.snapshotting
			s.reason = info.reason
		})

	filename := db.LTXPath(0, txID, txID)

	logArgs := []any{
		"txid", txID.String(),
		"offset", info.offset,
	}
	if checkpointing {
		logArgs = append(logArgs, "chkpt", "true")
	}
	if info.snapshotting {
		logArgs = append(logArgs, "snap", "true")
	}
	if info.reason != "" {
		logArgs = append(logArgs, "reason", info.reason)
	}
	db.Logger.Debug("sync", logArgs...)

	// Prevent internal checkpoints during sync. Ignore if already in a checkpoint.
	if !checkpointing {
		db.chkMu.RLock()
		defer db.chkMu.RUnlock()
	}

	fi, err := db.f.Stat()
	if err != nil {
		return result, err
	}
	mode := fi.Mode()
	commit := uint32(fi.Size() / int64(db.pageSize))

	walFile, err := os.Open(db.WALPath())
	if err != nil {
		return result, err
	}
	defer walFile.Close()

	walReaderLogger := db.Logger.With(LogKeySubsystem, LogSubsystemWALReader)
	var rd *WALReader
	if info.offset == WALHeaderSize {
		if rd, err = NewWALReader(walFile, walReaderLogger); err != nil {
			return result, fmt.Errorf("new wal reader: %w", err)
		}
	} else {
		// carlos #2140: upstream reads the new WAL from its header when the
		// last copied frame is gone, as if verify had said so. Whether that
		// loses anything is verify's to say, and it saw another WAL.
		var pfmError *PrevFrameMismatchError
		if rd, err = NewWALReaderWithOffset(ctx, walFile, info.offset, info.salt1, info.salt2, walReaderLogger); errors.As(err, &pfmError) && errors.Is(err, io.EOF) {
			db.fullNextSync.Store(true)
			return result, fmt.Errorf("%w: %w", ErrWALChanged, err)
		} else if err != nil {
			return result, fmt.Errorf("new wal reader with offset: %w", err)
		}
	}
	if err := db.step("opened"); err != nil {
		return result, err
	}

	// Build a mapping of changed page numbers and their latest content.
	db.setSyncDiagPhase(diagPhaseSyncPageMap,
		func(s *diagState) {
			s.txID = txID
			s.snapshotting = info.snapshotting
			s.reason = info.reason
		})
	pageMap, maxOffset, walCommit, err := rd.PageMap(ctx)
	if err != nil {
		return result, fmt.Errorf("page map: %w", err)
	}
	if walCommit > 0 {
		commit = walCommit
	}
	// carlos #2140: whatever that found, nothing new included, is about the
	// WAL verify saw only if this is still that one. Its salts change before
	// anything else in it does, and never change back.
	if same, err := db.walHasSalts(info.salt1, info.salt2); err != nil {
		return result, fmt.Errorf("re-read wal header: %w", err)
	} else if !same {
		return result, ErrWALChanged
	}
	if err := db.step("mapped"); err != nil {
		return result, err
	}
	if info.snapshotting && FullImageReadHook != nil {
		FullImageReadHook(db.WALPath())
	}

	var sz int64
	if maxOffset > 0 {
		sz = maxOffset - info.offset
	}
	assert(sz >= 0, fmt.Sprintf("wal size must be positive: sz=%d, maxOffset=%d, info.offset=%d", sz, maxOffset, info.offset))
	db.setSyncDiagPhase(diagPhaseSyncPrepareLTX,
		func(s *diagState) {
			s.txID = txID
			s.walSize = sz
			s.snapshotting = info.snapshotting
			s.reason = info.reason
		})

	// Track total WAL bytes synced.
	if sz > 0 {
		db.totalWALBytesCounter.Add(float64(sz))
	}

	// Exit if we have no new WAL pages and we aren't snapshotting.
	if !info.snapshotting && sz == 0 {
		// carlos #2140: at the end of the last LTX file's own WAL. A restarted
		// WAL with nothing in it changes nothing.
		if !info.restarted {
			db.allCopied = true
		}
		db.Logger.Log(ctx, internal.LevelTrace, "sync: skip", "reason", "no new wal pages")
		return result, nil
	}

	tmpFilename := filename + ".tmp"
	if err := internal.MkdirAll(filepath.Dir(tmpFilename), db.dirInfo); err != nil {
		return result, err
	}

	ltxFile, err := os.OpenFile(tmpFilename, os.O_RDWR|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return result, fmt.Errorf("open temp ltx file: %w", err)
	}
	defer func() { _ = os.Remove(tmpFilename) }()
	defer func() { _ = ltxFile.Close() }()

	uid, gid := internal.Fileinfo(db.fileInfo)
	_ = os.Chown(tmpFilename, uid, gid)

	db.Logger.Log(ctx, internal.LevelTrace, "encode header",
		"txid", txID.String(),
		"commit", commit,
		"walOffset", info.offset,
		"walSize", sz,
		"salt1", rd.salt1,
		"salt2", rd.salt2)

	timestamp := time.Now()
	enc, err := ltx.NewEncoder(ltxFile)
	if err != nil {
		return result, fmt.Errorf("new ltx encoder: %w", err)
	}
	if err := enc.EncodeHeader(ltx.Header{
		Version:   ltx.Version,
		Flags:     ltx.HeaderFlagNoChecksum,
		PageSize:  uint32(db.pageSize),
		Commit:    commit,
		MinTXID:   txID,
		MaxTXID:   txID,
		Timestamp: timestamp.UnixMilli(),
		WALOffset: info.offset,
		WALSize:   sz,
		WALSalt1:  rd.salt1,
		WALSalt2:  rd.salt2,
	}); err != nil {
		return result, fmt.Errorf("encode ltx header: %w", err)
	}

	// If we need a full snapshot, then copy from the database & WAL.
	// Otherwise, just copy incrementally from the WAL.
	if info.snapshotting {
		db.setSyncDiagPhase(diagPhaseWriteLTXFromDB,
			func(s *diagState) {
				s.txID = txID
				s.walSize = sz
				s.snapshotting = true
				s.reason = info.reason
			})
		if err := db.writeLTXFromDB(ctx, enc, walFile, commit, pageMap); err != nil {
			return result, fmt.Errorf("write ltx from db: %w", err)
		}
	} else {
		db.setSyncDiagPhase(diagPhaseWriteLTXFromWAL,
			func(s *diagState) {
				s.txID = txID
				s.walSize = sz
				s.snapshotting = false
				s.reason = info.reason
			})
		if err := db.writeLTXFromWAL(ctx, enc, walFile, pageMap); err != nil {
			return result, fmt.Errorf("write ltx from wal: %w", err)
		}
	}

	// Encode final trailer to the end of the LTX file.
	db.setSyncDiagPhase(diagPhaseCloseLTX, func(s *diagState) {
		s.txID = txID
		s.walSize = sz
	})
	if err := enc.Close(); err != nil {
		return result, fmt.Errorf("close ltx encoder: %w", err)
	}

	// carlos #1786, #2140: this read WAL frames at the offsets PageMap
	// recorded, a second time. A WAL restart between the two reads would put
	// other pages at those offsets, under the same page numbers. A restart
	// always changes the WAL header's salts, so a file stands only if they
	// are still the ones verify saw. Otherwise nothing is kept, and the next
	// sync asks verify again.
	if same, err := db.walHasSalts(info.salt1, info.salt2); err != nil {
		return result, fmt.Errorf("re-read wal header: %w", err)
	} else if !same {
		return result, ErrWALChanged
	}

	// Sync & close LTX file.
	db.setSyncDiagPhase(diagPhaseFsyncLTX, func(s *diagState) {
		s.txID = txID
		s.walSize = sz
	})
	if err := ltxFile.Sync(); err != nil {
		return result, fmt.Errorf("sync ltx file: %w", err)
	}
	if err := ltxFile.Close(); err != nil {
		return result, fmt.Errorf("close ltx file: %w", err)
	}

	// Atomically rename file to final path.
	db.setSyncDiagPhase(diagPhaseRenameLTX, func(s *diagState) {
		s.txID = txID
		s.walSize = sz
	})
	if err := os.Rename(tmpFilename, filename); err != nil {
		db.maxLTXFileInfos.Lock()
		delete(db.maxLTXFileInfos.m, 0) // clear cache if in unknown state
		db.maxLTXFileInfos.drops++
		db.maxLTXFileInfos.Unlock()
		db.invalidatePosCache()
		return result, fmt.Errorf("rename ltx file: %w", err)
	}

	if info.snapshotting {
		// carlos #1786: the full image a forced sync asked for is written.
		db.fullNextSync.Store(false)
	}
	db.allCopied = true

	result.synced = true
	result.l0FileInfo = &ltx.FileInfo{
		Level:     0,
		MinTXID:   txID,
		MaxTXID:   txID,
		CreatedAt: time.Now(),
		Size:      enc.N(),
	}

	encPos := enc.PostApplyPos()
	result.pos = &encPos

	// Track the logical end of WAL content for checkpoint decisions.
	// This is the WALOffset + WALSize from the LTX we just created.
	// Using this instead of file size prevents issue #997 where stale
	// frames with old salt values cause perpetual checkpoint triggering.
	finalOffset := info.offset + sz
	result.newWALSize = finalOffset

	db.setSyncDiagPhase(diagPhaseSyncComplete,
		func(s *diagState) {
			s.txID = txID
			s.walSize = sz
			s.lastSyncedWALOffset = finalOffset
			s.snapshotting = info.snapshotting
			s.reason = info.reason
		})

	db.Logger.Debug("db sync", "status", "ok")

	return result, nil
}

// ErrWALChanged is a sync that published nothing, because the WAL is not the
// one that verify decided about, or a SnapshotReader that ended early, because
// it is not the one the pages were noted in.
var ErrWALChanged = errors.New("the wal restarted while it was read; not kept")

// walHasSalts reports whether the WAL still has these salts.
func (db *DB) walHasSalts(salt1, salt2 uint32) (bool, error) {
	hdr, err := readWALHeader(db.WALPath())
	if err != nil {
		return false, err
	}
	return binary.BigEndian.Uint32(hdr[16:]) == salt1 && binary.BigEndian.Uint32(hdr[20:]) == salt2, nil
}

func (db *DB) writeLTXFromDB(ctx context.Context, enc *ltx.Encoder, walFile *os.File, commit uint32, pageMap map[uint32]int64) error {
	lockPgno := ltx.LockPgno(uint32(db.pageSize))
	data := make([]byte, db.pageSize)

	for pgno := uint32(1); pgno <= commit; pgno++ {
		if pgno == lockPgno {
			continue
		}

		// Check if the caller has canceled during processing.
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		default:
		}

		// If page exists in the WAL, read from there.
		if offset, ok := pageMap[pgno]; ok {
			db.Logger.Log(ctx, internal.LevelTrace, "encode page from wal", "txid", enc.Header().MinTXID, "offset", offset, "pgno", pgno, "type", "db+wal")

			if n, err := walFile.ReadAt(data, offset+WALFrameHeaderSize); err != nil {
				return fmt.Errorf("read page %d @ %d: %w", pgno, offset, err)
			} else if n != len(data) {
				return fmt.Errorf("short read page %d @ %d", pgno, offset)
			}

			if err := enc.EncodePage(ltx.PageHeader{Pgno: pgno}, data); err != nil {
				return fmt.Errorf("encode ltx frame (pgno=%d): %w", pgno, err)
			}
			continue
		}

		offset := int64(pgno-1) * int64(db.pageSize)
		db.Logger.Log(ctx, internal.LevelTrace, "encode page from database", "offset", offset, "pgno", pgno)

		// Otherwise read directly from the database file.
		if _, err := db.f.ReadAt(data, offset); err != nil {
			return fmt.Errorf("read database page %d: %w", pgno, err)
		}
		if err := enc.EncodePage(ltx.PageHeader{Pgno: pgno}, data); err != nil {
			return fmt.Errorf("encode ltx frame (pgno=%d): %w", pgno, err)
		}
	}

	return nil
}

func (db *DB) writeLTXFromWAL(ctx context.Context, enc *ltx.Encoder, walFile *os.File, pageMap map[uint32]int64) error {
	// Create an ordered list of page numbers since the LTX encoder requires it.
	pgnos := make([]uint32, 0, len(pageMap))
	for pgno := range pageMap {
		pgnos = append(pgnos, pgno)
	}
	slices.Sort(pgnos)

	data := make([]byte, db.pageSize)
	for _, pgno := range pgnos {
		if err := ctx.Err(); err != nil {
			return err // carlos #2144
		}
		offset := pageMap[pgno]

		db.Logger.Log(ctx, internal.LevelTrace, "encode page from wal", "txid", enc.Header().MinTXID, "offset", offset, "pgno", pgno, "type", "walonly")

		// Read source page using page map.
		if n, err := walFile.ReadAt(data, offset+WALFrameHeaderSize); err != nil {
			return fmt.Errorf("read page %d @ %d: %w", pgno, offset, err)
		} else if n != len(data) {
			return fmt.Errorf("short read page %d @ %d", pgno, offset)
		}

		// Write page to LTX encoder.
		if err := enc.EncodePage(ltx.PageHeader{Pgno: pgno}, data); err != nil {
			return fmt.Errorf("encode ltx frame (pgno=%d): %w", pgno, err)
		}
	}
	return nil
}

// Checkpoint performs a checkpoint on the WAL file.
func (db *DB) Checkpoint(ctx context.Context, mode string) (err error) {
	db.execMu.Lock()
	defer db.execMu.Unlock()
	db.beginSyncDiag(diagOpCheckpoint)
	defer func() { db.finishSyncDiag(err) }()

	exec, err := db.newSyncExecutor(ctx)
	if err != nil {
		return err
	} else if exec == nil {
		return nil
	}
	defer db.applySyncExecutor(exec, true)

	return db.checkpointWithExecutor(ctx, mode, exec)
}

// checkpoint performs a checkpoint on the WAL file and initializes a
// new shadow WAL file.
func (db *DB) checkpoint(ctx context.Context, mode string, state *syncState) error {
	pos, err := db.Pos()
	if err != nil {
		return fmt.Errorf("pos: %w", err)
	}

	exec := &syncExecutor{
		state: *state,
		pos:   pos,
	}
	if err := db.checkpointWithExecutor(ctx, mode, exec); err != nil {
		return err
	}

	*state = exec.state
	db.pos.Lock()
	pos = exec.pos
	db.pos.value = &pos
	db.pos.Unlock()
	if exec.l0FileInfo != nil {
		db.maxLTXFileInfos.Lock()
		info := *exec.l0FileInfo
		db.maxLTXFileInfos.m[0] = &info
		db.maxLTXFileInfos.Unlock()
	}
	return nil
}

func (db *DB) checkpointWithExecutor(ctx context.Context, mode string, exec *syncExecutor) error {
	db.setSyncDiagPhase(diagPhaseCheckpointLock,
		func(s *diagState) {
			s.checkpointMode = mode
			s.lastSyncedWALOffset = exec.state.lastSyncedWALOffset
		})
	// Try getting a checkpoint lock, will fail during snapshots.
	if !db.chkMu.TryLock() {
		db.Logger.Debug("no checkpoint while a snapshot is read", "mode", mode)
		return nil
	}
	defer db.chkMu.Unlock()

	// Read WAL header before checkpoint to check if it has been restarted.
	db.setSyncDiagPhase(diagPhaseCheckpointReadWALHeader,
		func(s *diagState) {
			s.checkpointMode = mode
			s.lastSyncedWALOffset = exec.state.lastSyncedWALOffset
		})
	hdr, err := readWALHeader(db.WALPath())
	if err != nil {
		return err
	}

	// Copy end of WAL before checkpoint to copy as much as possible.
	db.setSyncDiagPhase(diagPhaseCheckpointCopyBefore,
		func(s *diagState) {
			s.checkpointMode = mode
			s.lastSyncedWALOffset = exec.state.lastSyncedWALOffset
		})
	result, err := db.verifyAndSyncWithExecutor(ctx, true, exec)
	if err != nil {
		return fmt.Errorf("cannot copy wal before checkpoint: %w", err)
	}
	exec.applySyncResult(result)

	// carlos #2140: a checkpoint needs the read lock let go, and a commit
	// that lands before it is taken again can be backfilled and overwritten
	// uncopied. So nothing may commit then: the last copy, the checkpoint
	// and the new read lock run under the write lock. To hold that for a few
	// frames only, most of the WAL is backfilled first, under a read lock
	// renewed at its current end, which lets nothing restart.
	if err := db.step("copied"); err != nil {
		return err
	}
	db.setSyncDiagPhase(diagPhaseCheckpointExec,
		func(s *diagState) {
			s.checkpointMode = mode
			s.lastSyncedWALOffset = exec.state.lastSyncedWALOffset
		})
	if err := db.renewReadLock(ctx); err != nil {
		return fmt.Errorf("renew read lock: %w", err)
	}
	if err := db.step("renewed"); err != nil {
		return err
	}
	if _, _, err := db.execCheckpoint(ctx, db.db, CheckpointModePassive); err != nil {
		return err
	}
	if err := db.step("backfilled"); err != nil {
		return err
	}

	db.setSyncDiagPhase(diagPhaseCheckpointSnapshotBoundaryLock,
		func(s *diagState) {
			s.checkpointMode = mode
			s.lastSyncedWALOffset = exec.state.lastSyncedWALOffset
		})
	complete, err := db.checkpointLocked(ctx, mode, exec)
	if err != nil {
		return err
	}
	if err := db.step("unlocked"); err != nil {
		return err
	}

	// carlos patch: a PASSIVE checkpoint leaves the file as large as it ever
	// was. After a snapshot kept checkpoints out for long, cut it here, where
	// waiting for other readers holds up no commit.
	if size, err := db.walFileSize(); mode == CheckpointModePassive && err == nil && size >= walKeepSize {
		mode = CheckpointModeTruncate
	}
	if complete && mode != CheckpointModePassive {
		if err := db.resetWAL(ctx, mode); err != nil {
			return err
		}
	}

	// Issue a write to the WAL to ensure a new page is written.
	if _, err = db.db.ExecContext(ctx, `INSERT INTO _litestream_seq (id, seq) VALUES (1, 1) ON CONFLICT (id) DO UPDATE SET seq = seq + 1`); err != nil {
		return err
	}

	// If WAL hasn't been restarted, exit.
	db.setSyncDiagPhase(diagPhaseCheckpointVerifyRestart,
		func(s *diagState) {
			s.checkpointMode = mode
			s.lastSyncedWALOffset = exec.state.lastSyncedWALOffset
		})
	if other, err := readWALHeader(db.WALPath()); err != nil {
		return err
	} else if bytes.Equal(hdr, other) {
		exec.state.syncedSinceCheckpoint = false
		return nil
	}

	// Copy anything that may have occurred after the checkpoint.
	db.setSyncDiagPhase(diagPhaseCheckpointSnapshotBoundary,
		func(s *diagState) {
			s.checkpointMode = mode
			s.lastSyncedWALOffset = exec.state.lastSyncedWALOffset
		})
	result, err = db.verifyAndSyncWithExecutor(ctx, true, exec)
	if err != nil {
		return fmt.Errorf("cannot copy wal after checkpoint: %w", err)
	}
	exec.applySyncResult(result)

	exec.state.syncedSinceCheckpoint = false
	return nil
}

// checkpointLocked copies what is left of the WAL, backfills it and moves the
// read lock past it, with nothing able to commit meanwhile (carlos #2140). It
// reports whether the whole WAL was backfilled, which other readers can
// prevent. The modes other than PASSIVE wait for them, up to BusyTimeout.
func (db *DB) checkpointLocked(ctx context.Context, mode string, exec *syncExecutor) (complete bool, err error) {
	tx, err := db.lockWrites(ctx)
	if err != nil {
		return false, err
	}
	defer func() {
		if rerr := rollback(tx); rerr != nil {
			err = errors.Join(err, fmt.Errorf("release write lock: %w", rerr))
		}
	}()

	exec.verified = true
	result, err := db.verifyAndSyncWithExecutor(ctx, true, exec)
	exec.verified = false
	if err != nil {
		return false, fmt.Errorf("cannot copy wal for checkpoint: %w", err)
	}
	exec.applySyncResult(result)

	copied := db.allCopied
	if err := db.releaseReadLock(); err != nil {
		return false, fmt.Errorf("release read lock: %w", err)
	}
	if err := db.step("released"); err != nil {
		return false, err
	}
	for deadline := time.Now().Add(db.BusyTimeout); ; {
		complete, _, err = db.execCheckpoint(ctx, db.db, CheckpointModePassive)
		if err != nil || complete || mode == CheckpointModePassive || time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Millisecond):
		}
	}

	// Taken again whatever happened above, and even if ctx has ended.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), readLockTimeout)
	defer cancel()
	rtx, rerr := db.beginRead(rctx)
	if rerr == nil {
		if rerr = db.step("pinned"); rerr != nil {
			_ = rollback(rtx)
		}
	}
	if rerr != nil {
		return false, errors.Join(err, fmt.Errorf("reacquire read lock: %w", rerr))
	}
	db.rtx, db.allCopied = rtx, copied
	return complete, err
}

// readLockTimeout bounds taking the read lock again after a checkpoint.
const readLockTimeout = 5 * time.Second

// resetWAL runs a RESTART or TRUNCATE checkpoint of a WAL that is all
// backfilled, with rtx on the database file alone. All it waits for is other
// readers, up to BusyTimeout, and it waits here: SQLite would wait with the
// write lock held, and for rtx too when a commit has landed since. After such
// a commit there is nothing to reset, and it gives up (carlos #2140).
func (db *DB) resetWAL(ctx context.Context, mode string) error {
	conn, err := db.db.Conn(ctx)
	if err != nil {
		return err
	}
	// The timeout is put back even when setting it failed, which can be after
	// it took effect. A connection left without one is not used again.
	defer func() {
		if _, err := conn.ExecContext(context.WithoutCancel(ctx), fmt.Sprintf(`PRAGMA busy_timeout = %d`, db.BusyTimeout.Milliseconds())); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
		_ = conn.Close()
	}()
	if _, err := conn.ExecContext(ctx, `PRAGMA busy_timeout = 0`); err != nil {
		return err
	}
	for deadline := time.Now().Add(db.BusyTimeout); ; {
		complete, left, err := db.execCheckpoint(ctx, conn, mode)
		if err != nil && !isSQLiteBusyError(err) {
			return err
		}
		if complete || left || time.Now().After(deadline) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// execCheckpoint runs one SQLite checkpoint. It reports whether that did all
// of what mode asks, and, if not, whether frames are left to backfill.
func (db *DB) execCheckpoint(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, mode string) (complete, left bool, err error) {
	row, err := db.checkpointRow(ctx, q, mode)
	if err != nil {
		return false, false, err
	}
	return row[0] == 0 && row[1] == row[2], row[1] != row[2], nil
}

// checkpointRow is execCheckpoint with SQLite's own answer: 1 if something kept
// it from finishing, the frames in the WAL, and how many of those are in the
// database file. Both are -1 when another checkpoint was running.
func (db *DB) checkpointRow(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, mode string) (row [3]int, err error) {
	// Track checkpoint metrics.
	t := time.Now()
	defer func() {
		labels := prometheus.Labels{"mode": mode}
		db.checkpointNCounterVec.With(labels).Inc()
		if err != nil {
			db.checkpointErrorNCounterVec.With(labels).Inc()
		}
		db.checkpointSecondsCounterVec.With(labels).Add(float64(time.Since(t).Seconds()))
	}()

	// See: https://www.sqlite.org/pragma.html#pragma_wal_checkpoint
	rawsql := `PRAGMA wal_checkpoint(` + mode + `);`

	if err := q.QueryRowContext(ctx, rawsql).Scan(&row[0], &row[1], &row[2]); err != nil {
		return row, err
	}
	db.Logger.Debug("checkpoint", "mode", mode, "result", fmt.Sprintf("%d,%d,%d", row[0], row[1], row[2]))
	return row, nil
}

// SnapshotReader copies what the WAL holds and returns that position and a
// reader of the database there. It is for a start and a planned stop: unlike
// DB.Snapshot, the daily one, it commits nothing and does not ask for the
// write lock, so an app that keeps a write open does not hold it up. Until the
// reader has been read to its end or closed, no checkpoint and no snapshot of
// ours runs: whoever asks for it must do one of the two.
//
// carlos patch. What it reads is of one moment, because our read lock is never
// past the position:
//
//   - Pages committed up to the position come from the WAL, and nothing after
//     it is looked at.
//   - The rest come from the database file, where no checkpoint puts anything
//     past the read lock.
//   - With the read lock on a frame the WAL can't begin again. With it on the
//     database file alone, after an app put its whole WAL there, the next
//     commit does begin it again. The reader then ends with ErrWALChanged
//     instead of the file's end.
func (db *DB) SnapshotReader(ctx context.Context) (_ ltx.Pos, _ io.Reader, err error) {
	db.execMu.Lock()
	defer db.execMu.Unlock()
	if !db.IsOpen() { // the copy below would open it again
		return ltx.Pos{}, nil, &DBNotReadyError{Reason: "database closed"}
	}
	if db.PageSize() == 0 {
		db.Logger.Debug("page size not initialized yet", "pageSize", 0)
		return ltx.Pos{}, nil, &DBNotReadyError{Reason: "page size not initialized"}
	}
	// A snapshot that began just before this may have left the WAL for the next
	// commit to start again, under this one.
	if err := db.payOwedRow(ctx); err != nil {
		return ltx.Pos{}, nil, err
	}

	// Both under execMu, as a checkpoint and a daily snapshot take it.
	release := db.HoldSnapshots()
	db.chkMu.RLock()
	encoding := false
	defer func() {
		if !encoding {
			db.chkMu.RUnlock()
			release()
		}
	}()
	start, err := db.beginSnapshotReader(ctx)
	if err != nil {
		return ltx.Pos{}, nil, err
	}
	db.Logger.Debug("snapshot", "txid", start.pos.TXID.String(), "walEnd", start.walEnd)
	if err := db.step("reader begun"); err != nil {
		return ltx.Pos{}, nil, err
	}
	walFile, err := os.Open(db.WALPath())
	if err != nil {
		return ltx.Pos{}, nil, err
	}

	// Execute encoding in a separate goroutine so the caller can initialize before reading.
	pr, pw := io.Pipe()
	encoding = true
	go func() {
		defer release()
		defer db.chkMu.RUnlock()
		defer walFile.Close()
		err := db.encodeSnapshot(ctx, pw, start, walFile)
		if err != nil {
			// A WAL that began again can also be too short to read from.
			if same, serr := db.walHasSalts(start.salt1, start.salt2); serr == nil && !same {
				err = fmt.Errorf("%w: %w", ErrWALChanged, err)
			}
		}
		pw.CloseWithError(err) // closed with nil, it ends as a whole file does
	}()
	return start.pos, pr, nil
}

// beginSnapshotReader copies the WAL to its end and answers what the snapshot
// of that position is made of. execMu must be held, and chkMu for reading.
func (db *DB) beginSnapshotReader(ctx context.Context) (start snapshotStart, err error) {
	exec, err := db.newSyncExecutor(ctx) // takes the read lock if there is none
	if err != nil {
		return start, err
	} else if exec == nil {
		return start, &DBNotReadyError{Reason: "database not open"}
	}
	defer db.applySyncExecutor(exec, true)
	was, err := readWALHeader(db.WALPath())
	if err != nil {
		return start, fmt.Errorf("read wal header: %w", err)
	}
	result, err := db.verifyAndSyncWithExecutor(ctx, true, exec)
	if err != nil {
		// A WAL that began again meanwhile can be too short for the copy.
		if hdr, herr := readWALHeader(db.WALPath()); herr == nil && !bytes.Equal(hdr[16:24], was[16:24]) {
			err = fmt.Errorf("%w: %w", ErrWALChanged, err)
		}
		return start, fmt.Errorf("cannot copy wal before snapshot: %w", err)
	}
	exec.applySyncResult(result)
	last, err := db.ltxHeader(exec.pos.TXID)
	if err != nil {
		return start, err
	}
	hdr, err := readWALHeader(db.WALPath())
	if err != nil {
		return start, fmt.Errorf("read wal header: %w", err)
	}
	start = snapshotStart{pos: exec.pos, pageSize: db.pageSize, pages: last.Commit, moved: db.snapshots.moved.Load(),
		salt1: binary.BigEndian.Uint32(hdr[16:]), salt2: binary.BigEndian.Uint32(hdr[20:])}
	switch {
	case db.damaged == [2]uint32{start.salt1, start.salt2}:
		// The database file can hold commits of it that were not copied. Only a
		// snapshot that takes the write lock can tell, and one has.
		return start, errWALNotCopied
	case start.salt1 == last.WALSalt1 && start.salt2 == last.WALSalt2:
		start.walEnd = last.WALOffset + last.WALSize
	case db.allCopied:
		// It began again after the last one was copied and all put in the
		// database file, where the read lock now is: nothing is taken from it.
		start.walEnd = WALHeaderSize
	default:
		return start, ErrWALChanged
	}
	return start, nil
}

// snapshotStart is what a snapshot is of: the database at pos, whose last
// commit ends at walEnd in the WAL that has the salts.
type snapshotStart struct {
	pos          ltx.Pos
	pageSize     int
	pages        uint32 // its size
	walEnd       int64
	salt1, salt2 uint32

	// moved is snapshots.moved when it began. The read lock of that moment
	// keeps the pages as they are.
	moved int64

	// pinned says that the read lock was moved to the WAL's end: it can be on
	// the database file alone, and the next commit starts the WAL again.
	pinned bool

	// backfilled says that the database file holds it all.
	backfilled bool
}

// beginSnapshot copies what the WAL holds, moves the read lock to its end and
// backfills it, with nothing able to commit meanwhile. Position, read lock and
// files then name one state, and no commit after it reaches the snapshot:
//
//   - The database file stays as it is for as long as the read lock is held:
//     nothing past the lock is backfilled, and the rest already is. So the
//     snapshot is read from it alone, and the WAL may even restart, as the
//     next commit does to one that was all backfilled when the lock was taken.
//   - Another reader can keep some of the WAL from being backfilled. Then the
//     lock is on a frame, which lets nothing restart, and the snapshot takes
//     the pages it finds in the WAL up to walEnd from there.
//
// execMu must be held, and chkMu for reading.
func (db *DB) beginSnapshot(ctx context.Context) (start snapshotStart, err error) {
	exec, err := db.newSyncExecutor(ctx)
	if err != nil {
		return start, err
	} else if exec == nil {
		return start, &DBNotReadyError{Reason: "database not open"}
	}
	defer db.applySyncExecutor(exec, true)
	if err := db.ensureWALExists(ctx); err != nil {
		return start, fmt.Errorf("ensure wal exists: %w", err)
	}

	// Most of it without the write lock, as before a checkpoint.
	result, err := db.verifyAndSyncWithExecutor(ctx, true, exec)
	if err != nil {
		return start, fmt.Errorf("cannot copy wal before snapshot: %w", err)
	}
	exec.applySyncResult(result)
	if err := db.renewReadLock(ctx); err != nil {
		return start, fmt.Errorf("renew read lock: %w", err)
	}
	db.rowOwed = exec.pos.TXID // the next commit may start the WAL again (startWAL)
	if _, _, err := db.execCheckpoint(ctx, db.db, CheckpointModePassive); err != nil {
		return start, fmt.Errorf("backfill before snapshot: %w", err)
	}
	if err := db.step("snapshot backfilled"); err != nil {
		return start, err
	}

	tx, err := db.lockWrites(ctx)
	if err != nil {
		return start, err
	}
	defer func() {
		if rerr := rollback(tx); rerr != nil {
			err = errors.Join(err, fmt.Errorf("release write lock: %w", rerr))
		}
	}()
	// The app cut the WAL since: all of it was backfilled when the read lock
	// was taken. Nothing is lost, but there is no header to copy from until the
	// next commit, which can't come under this lock.
	if n, err := db.walFileSize(); err != nil {
		return start, fmt.Errorf("wal size: %w", err)
	} else if n < WALHeaderSize {
		return start, errWALCut
	}
	exec.verified = true
	result, err = db.verifyAndSyncWithExecutor(ctx, true, exec)
	exec.verified = false
	if err != nil {
		return start, fmt.Errorf("cannot copy wal for snapshot: %w", err)
	}
	exec.applySyncResult(result)
	if err := db.step("snapshot copied"); err != nil {
		return start, err
	}
	if err := db.renewReadLock(ctx); err != nil {
		return start, fmt.Errorf("renew read lock: %w", err)
	}
	start.pinned, db.rowOwed = true, exec.pos.TXID
	// SQLite counts the frames itself. Our own offset is unset after a start
	// that found nothing new. An app's checkpoint can be in the way. It may be
	// waiting for the write lock, and the app's commits do: Snapshot lets go of
	// it for BusyTimeout before it asks again.
	var row [3]int
	for deadline := time.Now().Add(min(db.BusyTimeout, 20*time.Millisecond)); ; {
		if row, err = db.checkpointRow(ctx, db.db, CheckpointModePassive); err != nil {
			return start, fmt.Errorf("backfill for snapshot: %w", err)
		} else if row[1] >= 0 {
			break
		} else if time.Now().After(deadline) {
			return start, errCheckpointRuns
		}
		select {
		case <-ctx.Done():
			return start, ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
	// The file can be larger than the database in it.
	if err := db.rtx.QueryRowContext(ctx, `PRAGMA page_count`).Scan(&start.pages); err != nil {
		return start, fmt.Errorf("page count: %w", err)
	}
	hdr, err := readWALHeader(db.WALPath())
	if err != nil {
		return start, fmt.Errorf("read wal header: %w", err)
	}
	start.pos = exec.pos
	start.pageSize = db.pageSize
	start.walEnd = WALHeaderSize + int64(row[1])*int64(WALFrameHeaderSize+db.pageSize)
	start.salt1 = binary.BigEndian.Uint32(hdr[16:])
	start.salt2 = binary.BigEndian.Uint32(hdr[20:])
	if row[1] > 0 {
		// A damaged frame is the WAL's end to the copy above, but not to
		// SQLite, which backfills what comes after it. The snapshot would hold
		// commits that its position does not.
		last, err := db.ltxHeader(start.pos.TXID)
		if err != nil {
			return start, err
		}
		if end := last.WALOffset + last.WALSize; last.WALSalt1 != start.salt1 || last.WALSalt2 != start.salt2 || end != start.walEnd {
			// The row that starts the WAL again would lose them, whenever it
			// gets in: a full image follows (verify). Not where no file of ours
			// has this WAL's salts yet: that is as upstream until a snapshot of
			// the next WAL. A full image sooner could hold half of a commit.
			db.damaged = [2]uint32{start.salt1, start.salt2}
			return start, fmt.Errorf("%w: it ends at %d and was copied to %d", errWALNotCopied, start.walEnd, end)
		}
	}
	start.moved = db.snapshots.moved.Load()
	start.backfilled = row[0] == 0 && row[1] == row[2]
	return start, nil
}

// ltxHeader reads the header of the local L0 file of txid.
func (db *DB) ltxHeader(txid ltx.TXID) (ltx.Header, error) {
	path := db.LTXPath(0, txid, txid)
	f, err := os.Open(path)
	if err != nil {
		return ltx.Header{}, NewLTXError("open", path, 0, uint64(txid), uint64(txid), err)
	}
	defer f.Close()
	dec := ltx.NewDecoder(f)
	if err := dec.DecodeHeader(); err != nil {
		return ltx.Header{}, NewLTXError("decode", path, 0, uint64(txid), uint64(txid), fmt.Errorf("%w: %w", ErrLTXCorrupted, err))
	}
	return dec.Header(), nil
}

// snapshotReader is the daily snapshot's reader. Its context ends with
// ErrSnapshotGaveWay or errSnapshotClosed when the snapshot is stopped.
func (db *DB) snapshotReader(ctx context.Context) (_ ltx.Pos, _ *io.PipeReader, _ context.Context, err error) {
	// Waited for here, where syncs go on and can stop the one being read.
	select {
	case db.snapshots.turn <- struct{}{}:
	case <-ctx.Done():
		return ltx.Pos{}, nil, nil, context.Cause(ctx)
	}
	encoding := false
	defer func() {
		if !encoding {
			<-db.snapshots.turn
		}
	}()

	db.execMu.Lock()
	defer db.execMu.Unlock()

	// Closed while this waited: what follows would open it again.
	if !db.IsOpen() {
		return ltx.Pos{}, nil, nil, &DBNotReadyError{Reason: "database closed"}
	}

	// A close that comes from here on waits for execMu, so it ends this first.
	ctx, end := context.WithCancelCause(ctx)
	unhook := context.AfterFunc(db.ctx, func() { end(errSnapshotClosed) })
	defer func() {
		if !encoding {
			unhook()
			end(nil)
		}
	}()
	if db.PageSize() == 0 {
		db.Logger.Debug("page size not initialized yet", "pageSize", 0)
		return ltx.Pos{}, nil, nil, &DBNotReadyError{Reason: "page size not initialized"}
	}

	// Taken under execMu, as a checkpoint takes it, so it never waits.
	db.chkMu.RLock()
	defer func() {
		if !encoding {
			db.chkMu.RUnlock()
		}
	}()

	if db.held.Load() > 0 {
		return ltx.Pos{}, nil, nil, errSnapshotHeld
	}
	start, err := db.beginSnapshot(ctx)
	defer func() {
		// One that is handed over leaves this to its caller.
		if !encoding && start.pinned && ctx.Err() == nil {
			err = errors.Join(err, db.startWAL(ctx))
		}
	}()
	if err != nil {
		return start.pos, nil, nil, err
	}
	db.Logger.Debug("snapshot", "txid", start.pos.TXID.String(), "walEnd", start.walEnd, "backfilled", start.backfilled)
	if err := db.step("snapshot begun"); err != nil {
		return start.pos, nil, nil, err
	}

	walFile, err := os.Open(db.WALPath())
	if err != nil {
		return start.pos, nil, nil, err
	}

	// Execute encoding in a separate goroutine so the caller can initialize before reading.
	pr, pw := io.Pipe()
	ctx, done := db.trackSnapshot(ctx, pw)
	encoding = true
	go func() {
		defer func() { <-db.snapshots.turn }()
		defer end(nil)
		defer unhook()
		defer done()
		defer db.chkMu.RUnlock()
		defer walFile.Close()
		defer func() { _ = db.step("snapshot ended") }()
		// Closed with nil, the pipe ends as a whole file does.
		pw.CloseWithError(db.encodeSnapshot(ctx, pw, start, walFile))
	}()

	return start.pos, pr, ctx, nil
}

// encodeSnapshot writes start's snapshot to w.
func (db *DB) encodeSnapshot(ctx context.Context, w io.Writer, start snapshotStart, walFile *os.File) error {
	pageMap := map[uint32]int64{} // the pages to take from the WAL
	if !start.backfilled {
		rd, err := NewWALReader(walFile, db.Logger.With(LogKeySubsystem, LogSubsystemWALReader))
		if err != nil {
			return fmt.Errorf("new wal reader: %w", err)
		}
		if rd.salt1 != start.salt1 || rd.salt2 != start.salt2 {
			return errWALRestarted
		}
		if pageMap, _, _, err = rd.pageMapTo(ctx, start.walEnd); err != nil {
			return fmt.Errorf("page map: %w", err)
		}
	}
	walOffset, walSize := snapshotHeaderWALRange(start.walEnd, int64(WALFrameHeaderSize+start.pageSize))

	db.Logger.Debug("encode snapshot header",
		"txid", start.pos.TXID.String(),
		"commit", start.pages,
		"walOffset", walOffset,
		"walSize", walSize,
		"salt1", start.salt1,
		"salt2", start.salt2)

	enc, err := ltx.NewEncoder(w)
	if err != nil {
		return fmt.Errorf("new ltx encoder: %w", err)
	}
	if err := enc.EncodeHeader(ltx.Header{
		Version:   ltx.Version,
		Flags:     ltx.HeaderFlagNoChecksum,
		PageSize:  uint32(start.pageSize),
		Commit:    start.pages,
		MinTXID:   1,
		MaxTXID:   start.pos.TXID,
		Timestamp: time.Now().UnixMilli(),
		WALOffset: walOffset,
		WALSize:   walSize,
		WALSalt1:  start.salt1,
		WALSalt2:  start.salt2,
	}); err != nil {
		return fmt.Errorf("encode ltx snapshot header: %w", err)
	}

	if err := db.writeLTXFromDB(ctx, enc, walFile, start.pages, pageMap); err != nil {
		return fmt.Errorf("write snapshot ltx: %w", err)
	}

	// The locks rule both out. If one came all the same, the pages may be
	// other pages, and this must not become a backup.
	if db.snapshots.moved.Load() != start.moved {
		return errors.New("the read lock was let go during snapshot")
	}
	if !start.backfilled {
		hdr, err := readWALHeader(db.WALPath())
		if err != nil {
			return fmt.Errorf("read wal header after snapshot: %w", err)
		}
		if binary.BigEndian.Uint32(hdr[16:]) != start.salt1 || binary.BigEndian.Uint32(hdr[20:]) != start.salt2 {
			return errWALRestarted
		}
	}

	if err := enc.Close(); err != nil {
		return fmt.Errorf("close ltx snapshot encoder: %w", err)
	}
	return nil
}

// Compact performs a compaction of the LTX file at the previous level into dstLevel.
// Returns metadata for the newly written compaction file. Returns ErrNoCompaction
// if no new files are available to be compacted.
func (db *DB) Compact(ctx context.Context, dstLevel int) (*ltx.FileInfo, error) {
	info, err := db.compactor.Compact(ctx, dstLevel)
	if err != nil {
		return nil, err
	}

	// If this is L1, clean up L0 files using the time-based retention policy.
	if dstLevel == 1 {
		if err := db.EnforceL0RetentionByTime(ctx); err != nil {
			// Don't log context cancellation errors during shutdown
			if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				db.Logger.Error("enforce L0 time retention", "error", err)
			}
		}
	}

	return info, nil
}

// snapshotHeaderWALRange is the WAL range a snapshot's header names, the last
// frame it read, as litestream 0.5.15 has it.
func snapshotHeaderWALRange(maxOffset, frameSize int64) (offset, size int64) {
	if maxOffset <= WALHeaderSize || frameSize <= 0 {
		return WALHeaderSize, 0
	}
	offset = max(maxOffset-frameSize, WALHeaderSize)
	return offset, maxOffset - offset
}

var (
	errWALRestarted = errors.New("wal restarted during snapshot")

	// ErrSnapshotGaveWay is a snapshot stopped because the WAL grew too large
	// while it kept checkpoints out.
	ErrSnapshotGaveWay = errors.New("snapshot stopped: the wal grew too large while it was read")

	// errCheckpointRuns, errWALCut and errSnapshotHeld are as short of an
	// answer as a busy database is.
	errCheckpointRuns = errors.New("another checkpoint runs: the wal's end is unknown")
	errWALCut         = errors.New("the app cut the wal while a snapshot began")
	errSnapshotHeld   = errors.New("a snapshot of a start or a stop is being stored")

	errWALNotCopied = errors.New("the wal was not copied whole: is a frame damaged?")

	// errSnapshotClosed is a snapshot stopped because the database closes.
	errSnapshotClosed = fmt.Errorf("snapshot stopped: the database is closing: %w", context.Canceled)
)

const (
	// maxSnapshotWALGrowth is how much the WAL may grow during a snapshot.
	// It gives way earlier where that would leave less than diskReserve
	// free, but for minSnapshotWALGrowth or half of what is free it does not.
	maxSnapshotWALGrowth = 500 << 20
	minSnapshotWALGrowth = 16 << 20
	diskReserve          = 1 << 30

	// walKeepSize is the largest WAL file a checkpoint leaves as it is.
	walKeepSize = 64 << 20

	// snapshotTimeout ends an upload that is stuck. A database of more MB
	// than it has seconds gets a second for each.
	snapshotTimeout = time.Hour

	// snapshotTries is how often a snapshot asks for the write lock.
	snapshotTries = 20
)

// runningSnapshot is a snapshot whose encoder runs.
type runningSnapshot struct {
	pw      *io.PipeWriter
	cancel  context.CancelCauseFunc
	walSize int64 // the WAL file's size when it began
}

// trackSnapshot notes a snapshot being read, until done is called.
func (db *DB) trackSnapshot(ctx context.Context, pw *io.PipeWriter) (_ context.Context, done func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	size, _ := db.walFileSize()
	s := &runningSnapshot{pw: pw, cancel: cancel, walSize: size}
	db.snapshots.Lock()
	defer db.snapshots.Unlock()
	if db.snapshots.m == nil {
		db.snapshots.m = make(map[*runningSnapshot]struct{})
	}
	db.snapshots.m[s] = struct{}{}
	db.snapshots.wg.Add(1)
	return ctx, func() {
		db.snapshots.Lock()
		delete(db.snapshots.m, s)
		db.snapshots.Unlock()
		cancel(nil)
		db.snapshots.wg.Done()
	}
}

// stopSnapshots asks the encoders of the snapshots that match to stop. The
// reader of one that hasn't ended gets err, never an end of file, and it lets
// the checkpoint lock go once it has stopped.
func (db *DB) stopSnapshots(err error, match func(*runningSnapshot) bool) {
	db.snapshots.Lock()
	defer db.snapshots.Unlock()
	for s := range db.snapshots.m {
		if match(s) {
			s.cancel(err)
			s.pw.CloseWithError(err)
		}
	}
}

// stopSnapshotsIfWALGrew has the snapshots give way that would let the WAL
// fill the disk: each keeps every checkpoint out for as long as its upload
// takes, however long that is.
func (db *DB) stopSnapshotsIfWALGrew() {
	db.snapshots.Lock()
	n := len(db.snapshots.m)
	db.snapshots.Unlock()
	if n == 0 {
		return
	}
	size, err := db.walFileSize()
	if err != nil {
		return
	}
	limit := int64(maxSnapshotWALGrowth)
	if db.TruncatePageN > 0 {
		limit = min(limit, calcWALSize(uint32(db.pageSize), uint32(db.TruncatePageN)))
	}
	if free, ok := FreeSpace(filepath.Dir(db.path)); ok {
		limit = min(limit, max(free-diskReserve, min(minSnapshotWALGrowth, free/2)))
	}
	db.stopSnapshots(ErrSnapshotGaveWay, func(s *runningSnapshot) bool {
		grown := size - s.walSize
		return grown > 0 && grown >= limit
	})
}

// isSnapshotBusy reports whether err says only that a snapshot could not begin
// because the database was in use just then.
func isSnapshotBusy(err error) bool {
	return isSQLiteBusyError(err) || errors.Is(err, errCheckpointRuns) || errors.Is(err, errWALCut) || errors.Is(err, errSnapshotHeld)
}

// SnapshotDB writes a snapshot to the replica for the current position of the database.
func (db *DB) Snapshot(ctx context.Context) (*ltx.FileInfo, error) {
	// carlos patch: with a time limit, and ended with the snapshot itself: an
	// upload that waits for the network does not see its reader fail.
	limit := snapshotTimeout
	if fi, err := os.Stat(db.path); err == nil {
		limit = max(limit, time.Duration(fi.Size()>>20)*time.Second)
	}
	ctx, cancel := context.WithTimeoutCause(ctx, limit, fmt.Errorf("snapshot stopped: the upload took over %v", limit))
	defer cancel()
	uctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)

	// An app that writes without a pause can keep the write lock from us for
	// longer than BusyTimeout, as can a checkpoint of its own. Nothing has been
	// uploaded by then. A start or a stop that holds the snapshot back uses up
	// none of the tries: it ends by itself, and ctx ends the wait (#2144).
	pos, r, snap, err := db.snapshotReader(ctx)
	for busy := 0; isSnapshotBusy(err); {
		if !errors.Is(err, errSnapshotHeld) {
			if busy++; busy == snapshotTries {
				break
			}
		}
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-time.After(max(db.BusyTimeout, 10*time.Millisecond)): // never a spin
		}
		pos, r, snap, err = db.snapshotReader(ctx)
	}
	if err != nil {
		return nil, err
	}
	defer r.Close() // an encoder left waiting on it would keep the lock
	defer context.AfterFunc(snap, func() {
		if err := context.Cause(snap); errors.Is(err, ErrSnapshotGaveWay) || errors.Is(err, errSnapshotClosed) {
			stop(err)
		}
	})()
	db.execMu.Lock()
	err = db.startWAL(ctx)
	db.execMu.Unlock()
	if err != nil {
		db.Logger.Warn("the wal was not started again after a snapshot began", "error", err)
	}

	info, err := db.Replica.Client.WriteLTXFile(uctx, SnapshotLevel, 1, pos.TXID, r)
	if err != nil {
		if cause := context.Cause(uctx); cause != nil && !errors.Is(err, cause) {
			err = errors.Join(cause, err)
		}
		return info, err
	}

	db.maxLTXFileInfos.Lock()
	db.maxLTXFileInfos.m[SnapshotLevel] = info
	db.maxLTXFileInfos.Unlock()

	return info, nil
}

// startWAL writes and copies a row of ours, as a checkpoint does when it is
// done: the first write after either starts the WAL again, and CARLOS's write
// fence takes a WAL for lost that was never copied. An app's transaction that
// stays open would leave it one for as long. If one got in before this, so it
// does, as it can after a checkpoint.
//
// execMu must be held: a Close between the row and the copy would have the copy
// open the database again.
func (db *DB) startWAL(ctx context.Context) error {
	if db.db == nil {
		return nil
	}
	if err := db.writeSeq(ctx); err != nil {
		return err
	}
	db.rowOwed = 0
	return db.syncLocked(ctx)
}

// WriteOwedRow tries again to start the WAL, where a write of the app's kept
// startWAL from it. If that write is cancelled and nothing follows it, the WAL
// has begun again and nothing in it was ever copied, which the write fence can't
// tell from a write that didn't reach the store. It is owed once: whatever was
// copied since does as well. Like any write of ours it waits for the write lock
// for as long as BusyTimeout. The monitor calls it before each sync.
func (db *DB) WriteOwedRow(ctx context.Context) {
	db.execMu.Lock()
	defer db.execMu.Unlock()
	if err := db.payOwedRow(ctx); err != nil {
		db.Logger.Debug("the wal was not started again after a snapshot", "error", err)
	}
}

// payOwedRow writes the row, if it is still owed. execMu must be held.
func (db *DB) payOwedRow(ctx context.Context) error {
	if db.rowOwed == 0 {
		return nil
	}
	if pos, err := db.Pos(); err != nil {
		return err
	} else if pos.TXID != db.rowOwed {
		db.rowOwed = 0
		return nil
	}
	return db.startWAL(ctx)
}

// HoldSnapshots keeps a snapshot of ours from beginning until the func it
// returns is called, which may be more than once. One moves the read lock, and
// the next commit then starts the WAL again under whoever reads it.
func (db *DB) HoldSnapshots() (release func()) {
	db.held.Add(1)
	return sync.OnceFunc(func() { db.held.Add(-1) })
}

// writeSeq commits a row of ours.
func (db *DB) writeSeq(ctx context.Context) error {
	_, err := db.db.ExecContext(ctx, `INSERT INTO _litestream_seq (id, seq) VALUES (1, 1) ON CONFLICT (id) DO UPDATE SET seq = seq + 1`)
	return err
}

// FullImageReadHook, when set, runs in a snapshotting sync between its
// two reads of the WAL (carlos #1786): tests only.
var FullImageReadHook func(walPath string)

// StepHook, when set, runs between the steps of a sync and of a checkpoint,
// with the name of the step just done. An error it returns is that step's:
// tests only.
var StepHook func(dbPath, step string) error

// FreeSpace is the space left for this process on the disk that holds dir.
// Only tests replace it.
var FreeSpace = freeSpace

func (db *DB) step(name string) error {
	if h := StepHook; h != nil {
		return h(db.path, name)
	}
	return nil
}

// ForceFullSync makes the next sync a full image (carlos #1786; see
// fullNextSync). Set it before the first sync.
func (db *DB) ForceFullSync() { db.fullNextSync.Store(true) }

// EnforceSnapshotRetention enforces retention of the snapshot level in the database by timestamp.
func (db *DB) EnforceSnapshotRetention(ctx context.Context, timestamp time.Time) (minSnapshotTXID ltx.TXID, err error) {
	db.Logger.Debug("enforcing snapshot retention", "timestamp", timestamp)

	// Normal operation - use fast timestamps
	itr, err := db.Replica.Client.LTXFiles(ctx, SnapshotLevel, 0, false)
	if err != nil {
		return 0, fmt.Errorf("fetch ltx files: %w", err)
	}
	defer itr.Close()

	var deleted []*ltx.FileInfo
	var snapshots []*ltx.FileInfo
	var lastInfo *ltx.FileInfo
	for itr.Next() {
		info := itr.Item()
		snapshots = append(snapshots, info)
		lastInfo = info

		// If this snapshot is before the retention timestamp, mark it for deletion.
		if info.CreatedAt.Before(timestamp) {
			deleted = append(deleted, info)
			continue
		}
	}

	// carlos (#1766): a listing that failed is not an empty one. Without
	// this, a failed LIST page ends the loop as if there were no files,
	// and the pass deletes nothing yet reports success.
	if err := itr.Err(); err != nil {
		return 0, fmt.Errorf("fetch ltx files: %w", err)
	}

	// If this is the snapshot level, we need to ensure that at least one snapshot exists.
	if len(deleted) > 0 && deleted[len(deleted)-1] == lastInfo {
		deleted = deleted[:len(deleted)-1]
	}

	for i, info := range snapshots {
		if slices.Contains(deleted, info) {
			continue
		}
		if i > 0 {
			minSnapshotTXID = snapshots[i-1].MaxTXID
		}
		break
	}

	// Remove files marked for deletion from remote storage (unless retention disabled).
	if !db.RetentionEnabled {
		db.Logger.Debug("skipping remote deletion (retention disabled)", "level", SnapshotLevel, "count", len(deleted))
	} else if err := db.Replica.Client.DeleteLTXFiles(ctx, deleted); err != nil {
		return 0, fmt.Errorf("remove ltx files: %w", err)
	}

	// Always clean up local files.
	for _, info := range deleted {
		localPath := db.LTXPath(SnapshotLevel, info.MinTXID, info.MaxTXID)
		db.Logger.Debug("deleting local ltx file", "level", SnapshotLevel, "minTXID", info.MinTXID, "maxTXID", info.MaxTXID, "path", localPath)

		if err := os.Remove(localPath); err != nil && !os.IsNotExist(err) {
			db.Logger.Error("failed to remove local ltx file", "path", localPath, "error", err)
		}
	}

	return minSnapshotTXID, nil
}

// EnforceL0RetentionByTime retains L0 files until they have been compacted into
// L1 and have existed for at least L0Retention.
func (db *DB) EnforceL0RetentionByTime(ctx context.Context) error {
	if db.L0Retention <= 0 {
		return nil
	}

	db.Logger.Debug("starting l0 retention enforcement", "retention", db.L0Retention)

	dbName := filepath.Base(db.Path())

	// Determine the highest TXID that has been compacted into L1.
	itr, err := db.Replica.Client.LTXFiles(ctx, 1, 0, false)
	if err != nil {
		return fmt.Errorf("fetch l1 files: %w", err)
	}
	var maxL1TXID ltx.TXID
	for itr.Next() {
		info := itr.Item()
		if info.MaxTXID > maxL1TXID {
			maxL1TXID = info.MaxTXID
		}
	}
	if err := itr.Close(); err != nil {
		return fmt.Errorf("close l1 iterator: %w", err)
	}
	if maxL1TXID == 0 {
		internal.L0RetentionGaugeVec.WithLabelValues(dbName, "eligible").Set(0)
		internal.L0RetentionGaugeVec.WithLabelValues(dbName, "not_compacted").Set(0)
		internal.L0RetentionGaugeVec.WithLabelValues(dbName, "too_recent").Set(0)
		return nil
	}

	threshold := time.Now().Add(-db.L0Retention)
	itr, err = db.Replica.Client.LTXFiles(ctx, 0, 0, false)
	if err != nil {
		return fmt.Errorf("fetch l0 files: %w", err)
	}
	defer itr.Close()

	var (
		deleted           []*ltx.FileInfo
		lastInfo          *ltx.FileInfo
		processedAll      = true
		totalFiles        int
		notCompactedCount int
		tooRecentCount    int
	)
	for itr.Next() {
		info := itr.Item()
		lastInfo = info
		totalFiles++

		createdAt := info.CreatedAt
		if createdAt.IsZero() {
			if fi, err := os.Stat(db.LTXPath(0, info.MinTXID, info.MaxTXID)); err == nil {
				createdAt = fi.ModTime().UTC()
			} else {
				createdAt = threshold
			}
		}

		if createdAt.After(threshold) {
			// L0 entries are ordered; once we reach a newer file we stop so we don't
			// create gaps between retained files. VFS expects contiguous coverage.
			processedAll = false
			tooRecentCount++
			break
		}

		if info.MaxTXID <= maxL1TXID {
			deleted = append(deleted, info)
		} else {
			notCompactedCount++
		}
	}

	// Count remaining files as too_recent if we stopped early
	if !processedAll {
		for itr.Next() {
			tooRecentCount++
		}
	}

	// Ensure we do not delete the newest L0 file only if we processed the entire level.
	if processedAll && len(deleted) > 0 && lastInfo != nil && deleted[len(deleted)-1] == lastInfo {
		deleted = deleted[:len(deleted)-1]
	}

	internal.L0RetentionGaugeVec.WithLabelValues(dbName, "eligible").Set(float64(len(deleted)))
	internal.L0RetentionGaugeVec.WithLabelValues(dbName, "not_compacted").Set(float64(notCompactedCount))
	internal.L0RetentionGaugeVec.WithLabelValues(dbName, "too_recent").Set(float64(tooRecentCount))

	db.Logger.Debug("l0 retention scan complete",
		"total_l0_files", totalFiles,
		"eligible_for_deletion", len(deleted),
		"not_compacted_yet", notCompactedCount,
		"too_recent", tooRecentCount,
		"max_l1_txid", maxL1TXID)

	if len(deleted) == 0 {
		return nil
	}

	if !db.RetentionEnabled {
		db.Logger.Debug("skipping remote deletion (retention disabled)", "level", 0, "count", len(deleted))
	} else if err := db.Replica.Client.DeleteLTXFiles(ctx, deleted); err != nil {
		return fmt.Errorf("remove expired l0 files: %w", err)
	}

	for _, info := range deleted {
		localPath := db.LTXPath(0, info.MinTXID, info.MaxTXID)
		db.Logger.Debug("deleting expired local l0 file", "minTXID", info.MinTXID, "maxTXID", info.MaxTXID, "path", localPath)
		if err := os.Remove(localPath); err != nil && !os.IsNotExist(err) {
			db.Logger.Error("failed to remove local l0 file", "path", localPath, "error", err)
		}
	}
	if len(deleted) > 0 {
		db.invalidatePosCache()
	}

	db.Logger.Info("l0 retention enforced", "deleted_count", len(deleted), "max_l1_txid", maxL1TXID)

	return nil
}

// EnforceRetentionByTXID enforces retention so that any LTX files below
// the target TXID are deleted. Always keep at least one file.
func (db *DB) EnforceRetentionByTXID(ctx context.Context, level int, txID ltx.TXID) (err error) {
	return db.compactor.EnforceRetentionByTXID(ctx, level, txID)
}

// monitor runs in a separate goroutine and monitors the database & WAL.
//
// Implements exponential backoff on repeated sync errors to prevent disk churn
// when persistent errors (like disk full) occur. See issue #927.
func (db *DB) monitor() {
	ticker := time.NewTicker(db.MonitorInterval)
	defer ticker.Stop()

	// Backoff state for error handling.
	var backoff time.Duration
	var lastLogTime time.Time
	var consecutiveErrs int

	for {
		// Wait for ticker or context close.
		select {
		case <-db.ctx.Done():
			return
		case <-ticker.C:
		}

		// If in backoff mode, wait additional time before retrying.
		if backoff > 0 {
			select {
			case <-db.ctx.Done():
				return
			case <-time.After(backoff):
			}
		}

		db.WriteOwedRow(db.ctx)

		// Sync the database to the shadow WAL.
		if err := db.Sync(db.ctx); err != nil && !errors.Is(err, context.Canceled) {
			consecutiveErrs++

			// Exponential backoff: MonitorInterval -> 2x -> 4x -> ... -> max
			if backoff == 0 {
				backoff = db.MonitorInterval
			} else {
				backoff *= 2
				if backoff > DefaultSyncBackoffMax {
					backoff = DefaultSyncBackoffMax
				}
			}

			// Log with rate limiting to avoid log spam during persistent errors.
			if time.Since(lastLogTime) >= SyncErrorLogInterval {
				db.Logger.Error("sync error",
					"error", err,
					"consecutive_errors", consecutiveErrs,
					"backoff", backoff)
				lastLogTime = time.Now()
			}

			// Try to clean up stale temp files after persistent disk errors.
			if isDiskFullError(err) && consecutiveErrs >= 3 {
				db.Logger.Warn("attempting temp file cleanup due to persistent disk errors")
				if cleanupErr := removeTmpFiles(db.metaPath); cleanupErr != nil {
					db.Logger.Error("temp file cleanup failed", "error", cleanupErr)
				}
			}
			continue
		}

		// Success - reset backoff and error counter.
		if consecutiveErrs > 0 {
			db.Logger.Info("sync recovered", "previous_errors", consecutiveErrs)
		}
		backoff = 0
		consecutiveErrs = 0
	}
}

// CRC64 returns a CRC-64 ISO checksum of the database and its current position.
//
// This function obtains a read lock so it prevents syncs from occurring until
// the operation is complete. The database will still be usable but it will be
// unable to checkpoint during this time.
//
// If dst is set, the database file is copied to that location before checksum.
//
// carlos: a checkpoint is skipped while a snapshot is read, and the checksum is
// then of a file that is behind the position. Nothing of ours calls this.
func (db *DB) CRC64(ctx context.Context) (uint64, ltx.Pos, error) {
	db.execMu.Lock()
	defer db.execMu.Unlock()

	exec, err := db.newSyncExecutor(ctx)
	if err != nil {
		return 0, ltx.Pos{}, err
	} else if exec == nil {
		return 0, ltx.Pos{}, os.ErrNotExist
	}
	defer db.applySyncExecutor(exec, true)

	// Force a RESTART checkpoint to ensure the database is at the start of the WAL.
	if err := db.checkpointWithExecutor(ctx, CheckpointModeRestart, exec); err != nil {
		return 0, ltx.Pos{}, err
	}

	// Seek to the beginning of the db file descriptor and checksum whole file.
	h := crc64.New(crc64.MakeTable(crc64.ISO))
	if _, err := db.f.Seek(0, io.SeekStart); err != nil {
		return 0, exec.pos, err
	} else if _, err := io.Copy(h, db.f); err != nil {
		return 0, exec.pos, err
	}
	return h.Sum64(), exec.pos, nil
}

// MaxLTXFileInfo returns the metadata for the last LTX file in a level.
// If cached, it will returned the local copy. Otherwise, it fetches from the replica.
//
// carlos #2144: the replica is asked without the lock. Every copy of the WAL
// takes it, and a store can take minutes to answer.
func (db *DB) MaxLTXFileInfo(ctx context.Context, level int) (ltx.FileInfo, error) {
	db.maxLTXFileInfos.Lock()
	info, ok := db.maxLTXFileInfos.m[level]
	drops := db.maxLTXFileInfos.drops
	db.maxLTXFileInfos.Unlock()
	if ok {
		return *info, nil
	}

	remoteInfo, err := db.Replica.MaxLTXFileInfo(ctx, level)
	if err != nil {
		return ltx.FileInfo{}, fmt.Errorf("cannot determine L%d max ltx file for %q: %w", level, db.Path(), err)
	}

	db.maxLTXFileInfos.Lock()
	defer db.maxLTXFileInfos.Unlock()
	if info, ok := db.maxLTXFileInfos.m[level]; ok {
		return *info, nil // a file written meanwhile
	}
	if db.maxLTXFileInfos.drops == drops {
		db.maxLTXFileInfos.m[level] = &remoteInfo
	}
	return remoteInfo, nil
}

// DefaultRestoreParallelism is the default parallelism when downloading WAL files.
const DefaultRestoreParallelism = 8

// DefaultFollowInterval is the default polling interval for follow mode.
const DefaultFollowInterval = 1 * time.Second

// IntegrityCheckMode specifies the level of integrity checking after restore.
type IntegrityCheckMode int

const (
	IntegrityCheckNone IntegrityCheckMode = iota
	IntegrityCheckQuick
	IntegrityCheckFull
)

// RestoreOptions represents options for DB.Restore().
type RestoreOptions struct {
	// Target path to restore into.
	// If blank, the original DB path is used.
	OutputPath string

	// Specific transaction to restore to.
	// If zero, TXID is ignored.
	TXID ltx.TXID

	// Point-in-time to restore database.
	// If zero, database restore to most recent state available.
	Timestamp time.Time

	// Specifies how many WAL files are downloaded in parallel during restore.
	Parallelism int

	// Follow enables continuous restore mode, polling for new LTX files
	// and applying them to the restored database. Similar to tail -f.
	Follow bool

	// FollowInterval specifies how often to poll for new LTX files in follow mode.
	FollowInterval time.Duration

	// IntegrityCheck specifies the level of integrity checking after restore.
	// Zero value (IntegrityCheckNone) skips the check for backward compatibility.
	IntegrityCheck IntegrityCheckMode
}

// NewRestoreOptions returns a new instance of RestoreOptions with defaults.
func NewRestoreOptions() RestoreOptions {
	return RestoreOptions{
		Parallelism:    DefaultRestoreParallelism,
		FollowInterval: DefaultFollowInterval,
	}
}

// Database metrics.
var (
	dbSizeGaugeVec = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "litestream_db_size",
		Help: "The current size of the real DB",
	}, []string{"db"})

	walSizeGaugeVec = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "litestream_wal_size",
		Help: "The current size of the real WAL",
	}, []string{"db"})

	totalWALBytesCounterVec = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "litestream_total_wal_bytes",
		Help: "Total number of bytes written to shadow WAL",
	}, []string{"db"})

	txIDIndexGaugeVec = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "litestream_txid",
		Help: "The current transaction ID",
	}, []string{"db"})

	syncNCounterVec = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "litestream_sync_count",
		Help: "Number of sync operations performed",
	}, []string{"db"})

	syncErrorNCounterVec = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "litestream_sync_error_count",
		Help: "Number of sync errors that have occurred",
	}, []string{"db"})

	syncSecondsCounterVec = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "litestream_sync_seconds",
		Help: "Time spent syncing shadow WAL, in seconds",
	}, []string{"db"})

	checkpointNCounterVec = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "litestream_checkpoint_count",
		Help: "Number of checkpoint operations performed",
	}, []string{"db", "mode"})

	checkpointErrorNCounterVec = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "litestream_checkpoint_error_count",
		Help: "Number of checkpoint errors that have occurred",
	}, []string{"db", "mode"})

	checkpointSecondsCounterVec = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "litestream_checkpoint_seconds",
		Help: "Time spent checkpointing WAL, in seconds",
	}, []string{"db", "mode"})

	compactionVerifyErrorCounterVec = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "litestream_compaction_verify_error_count",
		Help: "Number of post-compaction verification failures",
	}, []string{"db"})
)
