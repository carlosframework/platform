package dbdoor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/lease"
)

// ReplicaReader is the read half of a litestream replica client: the two
// methods a door or a planner may hold. The read-only client
// lease.ResolveReplica binds is one; so is a file replica client.
type ReplicaReader interface {
	LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error)
	OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error)
}

// ErrTooManyFiles: the replica lists more files than a bounded planner
// (PositionAndHistory) may read in one call (spec R1-13).
var ErrTooManyFiles = errors.New("dbdoor: the replica lists more files than the planner may read")

// ListLevel lists one level of rd in the door's wire shape, ordered by
// MinTXID, with an empty level as an empty list, and with S3's LastModified
// as CreatedAt (useMetadata false). The console's door and the box's planner
// both list through it, so a forwarded --at stops at the transaction an
// in-region one does (spec §6, T6).
func ListLevel(ctx context.Context, rd ReplicaReader, level int) (ListResponse, error) {
	return listLevel(ctx, rd, level, -1)
}

// listLevel is ListLevel that stops with ErrTooManyFiles once the level
// holds more than limit files, without listing the rest. A negative limit
// is no limit.
func listLevel(ctx context.Context, rd ReplicaReader, level, limit int) (ListResponse, error) {
	itr, err := rd.LTXFiles(ctx, level, 0, false)
	if err != nil {
		return ListResponse{}, err
	}
	out := ListResponse{Files: []LTXFile{}}
	for itr.Next() {
		if limit >= 0 && len(out.Files) >= limit {
			err = ErrTooManyFiles
			break
		}
		f := itr.Item()
		out.Files = append(out.Files, LTXFile{
			Level: level, MinTXID: uint64(f.MinTXID), MaxTXID: uint64(f.MaxTXID),
			Size: f.Size, CreatedAt: f.CreatedAt,
		})
	}
	if err == nil {
		err = itr.Err()
	}
	if cerr := itr.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return ListResponse{}, err
	}
	sort.Slice(out.Files, func(i, j int) bool { return out.Files[i].MinTXID < out.Files[j].MinTXID })
	return out, nil
}

// listing is a read-only litestream.ReplicaClient over rd that lists through
// ListLevel. It lists every level once, the uploads first and the snapshots
// last (a merge meanwhile then shows a file twice, never not at all), and
// keeps what it saw for the rest of the one call it serves, so a plan and a
// history scan in that call read the same snapshot of the replica.
type listing struct {
	rd       ReplicaReader
	maxFiles int // files the call may list across every level; negative: no cap
	mu       sync.Mutex
	levels   [][]LTXFile // each level as listed, from 0 up
	listed   int         // files listed so far, every level
}

func (l *listing) Type() string               { return "carlos-db-listing" }
func (l *listing) Init(context.Context) error { return nil }
func (l *listing) SetLogger(*slog.Logger)     {}

// files is level as listed in this call, listing whatever it has not yet.
// Past maxFiles listed files it is ErrTooManyFiles.
func (l *listing) files(ctx context.Context, level int) ([]LTXFile, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for len(l.levels) <= litestream.SnapshotLevel {
		limit := -1
		if l.maxFiles >= 0 {
			limit = l.maxFiles - l.listed
		}
		out, err := listLevel(ctx, l.rd, len(l.levels), limit)
		if err != nil {
			return nil, err
		}
		l.levels = append(l.levels, out.Files)
		l.listed += len(out.Files)
	}
	if level < 0 || level >= len(l.levels) {
		return nil, nil
	}
	return l.levels[level], nil
}

func (l *listing) LTXFiles(ctx context.Context, level int, seek ltx.TXID, _ bool) (ltx.FileIterator, error) {
	fs, err := l.files(ctx, level)
	if err != nil {
		return nil, err
	}
	return fileIterator(fs, level, seek), nil
}

// judgeAt judges a restore to at from this listing (lease.AtMoment), reading
// headers through rd, and dates its merged files for the plan and the restore
// that follow. It answers RestorePlan.MayStopShort.
func (l *listing) judgeAt(ctx context.Context, rd ReplicaReader, at time.Time) (bool, error) {
	infos, err := l.infos(ctx)
	if err != nil {
		return false, err
	}
	m, err := lease.AtMoment(ctx, rd, infos, at)
	if err != nil {
		return false, err
	}
	l.keep(m.Files)
	return m.MayStopShort, nil
}

// infos is every file listed. One without a time is ErrNoTimes.
func (l *listing) infos(ctx context.Context) ([]ltx.FileInfo, error) {
	var infos []ltx.FileInfo
	for level := 0; level <= litestream.SnapshotLevel; level++ {
		fs, err := l.files(ctx, level)
		if err != nil {
			return nil, err
		}
		for _, f := range fs {
			if f.CreatedAt.IsZero() {
				return nil, ErrNoTimes
			}
			infos = append(infos, ltx.FileInfo{Level: f.Level, MinTXID: ltx.TXID(f.MinTXID), MaxTXID: ltx.TXID(f.MaxTXID), Size: f.Size, CreatedAt: f.CreatedAt})
		}
	}
	return infos, nil
}

// keep takes the dates of infos, which infos gave.
func (l *listing) keep(infos []ltx.FileInfo) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for level := range l.levels {
		for i := range l.levels[level] {
			l.levels[level][i].CreatedAt = infos[0].CreatedAt
			infos = infos[1:]
		}
	}
}

// oldest is when the earliest file a restore can start from had arrived; zero
// when there is none.
func (l *listing) oldest() (oldest time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, fs := range l.levels {
		for _, f := range fs {
			if isHistoryStart(f) && (oldest.IsZero() || f.CreatedAt.Before(oldest)) {
				oldest = f.CreatedAt
			}
		}
	}
	return oldest
}

func (l *listing) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	return l.rd.OpenLTXFile(ctx, level, minTXID, maxTXID, offset, size)
}

func (l *listing) WriteLTXFile(context.Context, int, ltx.TXID, ltx.TXID, io.Reader) (*ltx.FileInfo, error) {
	return nil, errReadOnly
}

func (l *listing) DeleteLTXFiles(context.Context, []*ltx.FileInfo) error { return errReadOnly }

func (l *listing) DeleteAll(context.Context) error { return errReadOnly }

var _ litestream.ReplicaClient = (*listing)(nil)

// PlanFrom plans the restore RestoreAsOf would make through the door, from
// rd directly: the newest copy when at is zero, else the copy holding every
// file listed before at rounded down to its second. Its errors are
// RestoreAsOf's: ErrNothingReplicated, a *BeforeHistoryError naming the
// oldest point kept, ErrNoTimes, and the refusal of a copy that would leave
// newer work out (lease.CheckRestore) or of the moment (lease.AtMoment). A
// newest copy the planner refuses with every level listed is
// lease.ErrNoRestorableBackup; an error in the listing itself is returned as
// it is.
func PlanFrom(ctx context.Context, rd ReplicaReader, at time.Time) (RestorePlan, error) {
	return planChecked(ctx, &listing{rd: rd, maxFiles: -1}, at)
}

// planChecked is planFrom and the hidden-files check over the same listing. A
// moment is judged first, since that dates the files the plan goes by.
func planChecked(ctx context.Context, l *listing, at time.Time) (RestorePlan, error) {
	if !at.IsZero() {
		short, err := l.judgeAt(ctx, l, asOf(at))
		if err != nil {
			return RestorePlan{}, err
		}
		p, err := planFrom(ctx, l, at)
		if err != nil {
			return RestorePlan{}, err
		}
		p.MayStopShort = short
		return p, nil
	}
	p, err := planFrom(ctx, l, at)
	if err != nil {
		return RestorePlan{}, err
	}
	if err := lease.CheckRestore(ctx, l, 0); err != nil {
		return RestorePlan{}, err
	}
	return p, nil
}

// asOf is the bound litestream is given for a copy as of at: its whole
// second, never the zero time that means the newest copy.
func asOf(at time.Time) time.Time {
	if at.IsZero() {
		return at
	}
	if at = at.Truncate(time.Second); at.Before(EarliestAsOf) {
		return EarliestAsOf
	}
	return at
}

// PlanListed plans the newest copy exactly as PlanFrom(ctx, rd,
// time.Time{}) does, and returns with it the listing it planned from as a
// reader (the nightly drill's restore, member backups 2a R2). Its LTXFiles
// answers each level from what the plan listed (a level the plan did not
// list is listed once, then kept) and its OpenLTXFile reads rd, so a
// restore pinned to the plan's TXID through it lists nothing again and
// reads the same snapshot of the replica the plan did. A file compacted
// away since still answers its open with rd's error (os.ErrNotExist from
// the S3 client), which is the caller's cue to plan again. The reader has
// only those two methods: no write is reachable through it, not even by
// type assertion.
func PlanListed(ctx context.Context, rd ReplicaReader) (RestorePlan, ReplicaReader, error) {
	l := &listing{rd: rd, maxFiles: -1}
	plan, err := planChecked(ctx, l, time.Time{})
	if err != nil {
		return RestorePlan{}, nil, err
	}
	return plan, listedReader{l: l}, nil
}

// listedReader is a listing's read half and nothing else.
type listedReader struct{ l *listing }

func (r listedReader) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	return r.l.LTXFiles(ctx, level, seek, useMetadata)
}

func (r listedReader) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	return r.l.OpenLTXFile(ctx, level, minTXID, maxTXID, offset, size)
}

// planFrom is PlanFrom over a listing the caller made, so the caller can
// read the same listing afterwards.
func planFrom(ctx context.Context, l *listing, at time.Time) (RestorePlan, error) {
	ts := asOf(at)
	// The first call lists every level, so an error in the listing ends here.
	if _, err := l.files(ctx, 0); err != nil {
		return RestorePlan{}, err
	}
	infos, err := litestream.CalcRestorePlan(ctx, l, 0, ts, slog.Default())
	switch {
	case errors.Is(err, litestream.ErrTxNotAvailable) || errors.Is(err, litestream.ErrNoSnapshots):
		oldest := l.oldest()
		if !ts.IsZero() && !oldest.IsZero() {
			if !oldest.Before(ts) {
				return RestorePlan{}, &BeforeHistoryError{Oldest: historyBoundary(oldest)}
			}
			return RestorePlan{}, err
		}
		if ts.IsZero() {
			return RestorePlan{}, nothingOrUnrestorable(ctx, l)
		}
		return RestorePlan{}, ErrNothingReplicated
	case err != nil && ts.IsZero():
		// Every level was listed whole above, so this is the planner's own
		// refusal of what is there (a gap where a file is missing, or words
		// this code does not know), never the storage's: a restore of the
		// newest copy is refused the same way.
		return RestorePlan{}, fmt.Errorf("%w: %w", lease.ErrNoRestorableBackup, err)
	case err != nil:
		return RestorePlan{}, err
	case len(infos) == 0:
		return RestorePlan{}, ErrNothingReplicated
	}
	return finishPlan(ctx, l, infos, 0)
}

// PositionAndHistory plans the newest copy, exactly as PlanFrom(ctx, rd,
// time.Time{}) does, and finds where the kept history starts: the earliest
// --at a restore accepts, by the rule the CLI restore names in its
// *BeforeHistoryError. Both come from one listing of each level, so they
// describe the same moment of the replica. It is a display of the copy, not a
// restore, so nothing is refused for files it would leave out.
//
// It lists at most maxFiles files across every level and stops with
// ErrTooManyFiles past that (a maxFiles below 1 admits none). An empty
// replica is ErrNothingReplicated. known is false, and from zero, when the
// listing carries no times (the claim-mode door), since no --at can then be
// answered; the plan still stands.
func PositionAndHistory(ctx context.Context, rd ReplicaReader, maxFiles int) (plan RestorePlan, from time.Time, known bool, err error) {
	l := &listing{rd: rd, maxFiles: max(maxFiles, 0)}
	plan, err = planFrom(ctx, l, time.Time{})
	if err != nil {
		return RestorePlan{}, time.Time{}, false, err
	}
	infos, err := l.infos(ctx)
	if errors.Is(err, ErrNoTimes) {
		return plan, time.Time{}, false, nil
	}
	if err != nil {
		return RestorePlan{}, time.Time{}, false, err
	}
	l.keep(lease.DateMerged(infos)) // as a restore to a moment dates them
	oldest := l.oldest()
	if oldest.IsZero() {
		return plan, time.Time{}, false, nil
	}
	return plan, historyBoundary(oldest), true, nil
}

// RestoreLocal restores the replica c holds, a litestream file replica in a
// private directory (the db-read worker's, or the CLI's for a forwarded
// pull), exactly to target, at out, and proves it with lease.CheckDBContext.
// On failure nothing is left at out.
func RestoreLocal(ctx context.Context, c litestream.ReplicaClient, out string, target uint64) error {
	// litestream's compaction checks no context, so every read of the local
	// files checks it here, as the door path's downloaded.Read does (Astra
	// round 1 on plan 3, finding 2).
	if err := restoreOnce(ctx, ctxReplica{ReplicaClient: c, ctx: ctx}, out, target, time.Time{}); err != nil {
		removeCopy(out)
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return err
	}
	if err := checkDB(ctx, out); err != nil {
		removeCopy(out)
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return fmt.Errorf("%w: %v", ErrCheckFailed, err)
	}
	if err := ctx.Err(); err != nil {
		removeCopy(out)
		return err
	}
	return nil
}

// ctxReplica is a local replica client whose file reads stop once ctx is
// done.
type ctxReplica struct {
	litestream.ReplicaClient
	ctx context.Context
}

func (c ctxReplica) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	if err := c.ctx.Err(); err != nil {
		return nil, err
	}
	rc, err := c.ReplicaClient.OpenLTXFile(ctx, level, minTXID, maxTXID, offset, size)
	if err != nil {
		return nil, err
	}
	return ctxReadCloser{ReadCloser: rc, ctx: c.ctx}, nil
}

type ctxReadCloser struct {
	io.ReadCloser
	ctx context.Context
}

func (r ctxReadCloser) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.ReadCloser.Read(p)
}
