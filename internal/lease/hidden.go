package lease

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/replicagen"
)

// The hidden-files check (#2137). A restore starts at a snapshot and reads
// only the files numbered after it. When a box that was lost had written its
// snapshot ahead of its uploads, a box that took over could number its own
// files below that snapshot: they hold newer work, and a restore would
// leave them out and give back the older database with no error. Every
// backup file carries the time it was made, so a file numbered at or below
// the snapshot and made after it says so. A box that is only behind its own
// snapshot made its files before it, however late they arrive.
//
// A restore to an earlier moment is refused as soon as any snapshot in the
// backup has such a file, whatever the moment. The numbers were then used by
// two boxes, and no listing says which of them a file from before that moment
// belongs to: a store that dates files to a copy, or a late upload, can put
// the two boxes' files in any order. Some moments that would be whole are
// refused with the others.
//
// It reads headers, not data, and only the headers of files that arrived
// after the snapshot was made. It says what this restore would leave out,
// not what an earlier start already did: once a box that started from the
// older database has written a snapshot, that is the newest there is. It
// cannot see work a late upload has overwritten, or that never reached the
// replica, and it compares times two boxes wrote (hiddenClockSkew).
//
// A box that wrote hidden files and went on past the snapshot with a full
// image is refused too, until it writes another snapshot: nothing in
// the image says whether its box had read them.
//
// It can only refuse on a file it can still see. These wrong restores still
// get through:
//
//   - A merge that holds both boxes' files. The next box uploaded its changes
//     with no full image first, and one merge took the lost box's last
//     uploads and the next box's first. A restore that reads that merge puts
//     the lost box's pages over the next box's. Releases before v0.54.0
//     uploaded that way; a later one does only if a late upload of the lost
//     box replaced its full image.
//   - The next box's first files are gone. Clean-up removed the files it
//     numbered below the snapshot and kept a later merge that reaches past
//     it. The restore puts that merge on the lost box's snapshot, and changes
//     made only in the removed files are missing. This needs no old release.
//   - A merge says when its last file was made, not its first. One that ends
//     with a late upload of the lost box looks as old as that upload, so once
//     the next box's own files are gone nothing shows that it holds them. The
//     restore leaves the merge out, and those changes are missing. This needs
//     no old release.
//   - The next box's files were replaced by the lost box's late uploads, or
//     its own snapshot landed on the lost box's number.
//   - The clocks hide it: the next box's files carry times no more than
//     hiddenClockSkew after the snapshot's, or the store dates them before it.
//   - An earlier start already used the older database and has written a
//     snapshot since. That snapshot is the newest there is.
//
// The first three end with the first good snapshot numbered above the files
// concerned, for a restore of the newest copy. A restore to a moment before that
// snapshot can still get through wrongly, once the files that show it are gone.

// hiddenClockSkew is how much later than the snapshot a file must have been
// made to count as newer than it. A box takes an instance over at least one
// expired lease after its last holder, which is minutes. A variable only so
// a test's boxes need not wait as long.
var hiddenClockSkew = 5 * time.Second

// hiddenReads is how many headers are read at once: what the console lets
// one reader hold open (dbMaxStreamsPerPrincipal).
const hiddenReads = 4

// ErrHiddenFiles: a restore of the copy would leave out files made after
// the snapshot it starts from, or can't be shown not to. The error is a
// *HiddenError.
var ErrHiddenFiles = fmt.Errorf("%w: files made after a snapshot are numbered below it", ErrNoRestorableBackup)

// ErrNotABackupFile: a listed backup file whose first bytes are not one, so
// nothing can say whether a restore leaves newer work out.
var ErrNotABackupFile = fmt.Errorf("%w: a file is not a readable backup file", ErrNoRestorableBackup)

// HiddenError names what a restore would have left out.
type HiddenError struct {
	Base     ltx.FileInfo // the file the restore starts from
	BaseMade time.Time
	Files    int          // how many files it would leave out
	File     ltx.FileInfo // the newest of them
	FileMade time.Time
	// Moment is a restore to an earlier moment. Base is then a snapshot whose
	// numbers two boxes used, and need not be what the restore starts from.
	Moment bool

	leftOut []ltx.FileInfo // the Files of them
}

func (e *HiddenError) Error() string {
	base, end := "the restore starts at", ""
	if e.Moment {
		base, end = "no earlier moment is restored: two boxes used the numbers of", ", so nothing says which files belong together"
	}
	return fmt.Sprintf("%s %s (level %d), made %s, and %d files at or below it were made later, the newest %s (level %d) at %s%s: %v",
		base, span(e.Base), e.Base.Level, stamp(e.BaseMade), e.Files, span(e.File), e.File.Level, stamp(e.FileMade), end, ErrHiddenFiles)
}

func (e *HiddenError) Unwrap() error { return ErrHiddenFiles }

func span(f ltx.FileInfo) string { return fmt.Sprintf("%s-%s", f.MinTXID, f.MaxTXID) }
func stamp(t time.Time) string   { return t.UTC().Format(time.RFC3339) }

// CheckRestore asks whether the restore litestream would plan from rd leaves
// newer work out: the newest copy, or the one at txid when it is not zero. A
// restore to a moment asks AtMoment. It writes nothing. nil also means there
// is no such restore: a plan that fails is the restore's own answer to give.
// An error that is not an ErrNoRestorableBackup means the check could not be
// made.
func CheckRestore(ctx context.Context, rd ReplicaReader, txid uint64) error {
	infos, err := listDated(ctx, rd)
	if err != nil {
		return fmt.Errorf("lease: list the replica to check a restore: %w", err)
	}
	return checkListed(ctx, rd, infos, ltx.TXID(txid))
}

// CheckReplica is CheckRestore of the newest copy at s3://bucket/loc, in the
// root layout, for a caller about to stop or move the instance that wrote it.
// It reads when each file was made whatever the store says of it: a move's
// landing judges a copy, where every file is as new as the copy.
func CheckReplica(ctx context.Context, bucket, loc, region string) error {
	r, err := BindReplica(ctx, bucket, loc, region, replicagen.Root)
	if err != nil {
		return err
	}
	return checkMoved(ctx, r.Client)
}

func checkMoved(ctx context.Context, rd ReplicaReader) error {
	infos, err := listDated(ctx, rd)
	if err != nil {
		return fmt.Errorf("lease: list the replica to check a move: %w", err)
	}
	for i := range infos {
		infos[i].CreatedAt = time.Time{}
	}
	return checkListed(ctx, rd, infos, 0)
}

// listDated lists every backup file rd holds, each dated by its arrival at
// the store, a level at a time, the uploads first and the snapshots last. A
// merge puts its file one level up and only then removes what it was made
// from, so a merge meanwhile shows a file twice. The other way round it would
// show it not at all, and hide what a restore leaves out.
func listDated(ctx context.Context, rd ReplicaReader) ([]ltx.FileInfo, error) {
	var infos []ltx.FileInfo
	for level := 0; level <= litestream.SnapshotLevel; level++ {
		itr, err := rd.LTXFiles(ctx, level, 0, false)
		if err != nil {
			return nil, err
		}
		for itr.Next() {
			infos = append(infos, *itr.Item())
		}
		if err := errors.Join(itr.Err(), itr.Close()); err != nil {
			return nil, err
		}
	}
	return infos, nil
}

// checkListed is CheckRestore over a listing already made.
func checkListed(ctx context.Context, rd ReplicaReader, infos []ltx.FileInfo, txid ltx.TXID) error {
	return (&hiddenCheck{rd: rd, infos: infos, made: map[fileKey]time.Time{}}).judge(ctx, txid)
}

type fileKey struct {
	level    int
	min, max ltx.TXID
}

func keyOf(f ltx.FileInfo) fileKey { return fileKey{f.Level, f.MinTXID, f.MaxTXID} }

type hiddenCheck struct {
	rd    ReplicaReader
	infos []ltx.FileInfo

	mu   sync.Mutex
	made map[fileKey]time.Time // each header read so far
}

// judge is the whole rule for the newest copy, or for one transaction. nil is
// a restore that loses nothing, or that litestream refuses itself.
func (c *hiddenCheck) judge(ctx context.Context, txid ltx.TXID) error {
	plan, err := litestream.CalcRestorePlan(ctx, &pinnedLTX{infos: c.infos}, txid, time.Time{}, slog.Default())
	if err != nil || len(plan) == 0 {
		return nil
	}
	// Only a snapshot is ever written ahead of the uploads. Any other first
	// file was merged from the uploads it covers, and holds them.
	if plan[0].Level != litestream.SnapshotLevel {
		return nil
	}
	return c.newerThan(ctx, *plan[0], c.leftOut(plan))
}

// reused refuses a backup with a file made after a snapshot that is numbered
// at or above it: two boxes used the same numbers.
func (c *hiddenCheck) reused(ctx context.Context) error {
	for _, s := range c.infos {
		if s.Level != litestream.SnapshotLevel {
			continue
		}
		var under []ltx.FileInfo
		for _, f := range c.infos {
			if f.MaxTXID <= s.MaxTXID && keyOf(f) != keyOf(s) {
				under = append(under, f)
			}
		}
		err := c.newerThan(ctx, s, under)
		var h *HiddenError
		if errors.As(err, &h) {
			h.Moment = true
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// leftOut is every listed file the plan neither reads nor holds in a merged
// file it reads. A file that ends at or below the plan's first counts even
// inside a merged one: that one may begin with the lost box's uploads, which
// the first file replaced.
func (c *hiddenCheck) leftOut(plan []*ltx.FileInfo) []ltx.FileInfo {
	var out []ltx.FileInfo
	reach := plan[len(plan)-1].MaxTXID
next:
	for _, f := range c.infos {
		if f.MaxTXID > reach {
			continue
		}
		for i, p := range plan {
			if keyOf(*p) == keyOf(f) || i > 0 && f.MaxTXID > plan[0].MaxTXID && p.MinTXID <= f.MinTXID && f.MaxTXID <= p.MaxTXID {
				continue next
			}
		}
		out = append(out, f)
	}
	return out
}

// newerThan refuses if any of fs was made more than hiddenClockSkew after base.
// A file that was already stored when base was made cannot be one, so its
// header is not read. Both of base's times bound that: the one its box
// wrote and the store's own, which is in whole seconds.
func (c *hiddenCheck) newerThan(ctx context.Context, base ltx.FileInfo, fs []ltx.FileInfo) error {
	if len(fs) == 0 {
		return nil
	}
	made, err := c.madeAt(ctx, base)
	if err != nil {
		return err
	}
	stored := made
	if !base.CreatedAt.IsZero() && base.CreatedAt.Before(made) {
		stored = base.CreatedAt
	}
	var ask []ltx.FileInfo
	for _, f := range fs {
		if f.CreatedAt.IsZero() || !f.CreatedAt.Before(stored.Truncate(time.Second)) {
			ask = append(ask, f)
		}
	}
	if err := c.readHeaders(ctx, ask); err != nil {
		return err
	}
	h := &HiddenError{Base: base, BaseMade: made}
	for _, f := range ask {
		m, err := c.madeAt(ctx, f)
		if err != nil {
			return err
		}
		if !m.After(made.Add(hiddenClockSkew)) {
			continue
		}
		h.Files++
		h.leftOut = append(h.leftOut, f)
		if m.After(h.FileMade) {
			h.File, h.FileMade = f, m
		}
	}
	if h.Files == 0 {
		return nil
	}
	return h
}

// readHeaders reads the headers of fs, hiddenReads at a time, and stops at
// the first error.
func (c *hiddenCheck) readHeaders(ctx context.Context, fs []ltx.FileInfo) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	slots := make(chan struct{}, hiddenReads)
	var wg sync.WaitGroup
	for _, f := range fs {
		slots <- struct{}{}
		if ctx.Err() != nil {
			<-slots
			break
		}
		wg.Go(func() {
			defer func() { <-slots }()
			if _, err := c.madeAt(ctx, f); err != nil {
				cancel(err)
			}
		})
	}
	wg.Wait()
	return context.Cause(ctx)
}

// madeAt is the time in f's header.
func (c *hiddenCheck) madeAt(ctx context.Context, f ltx.FileInfo) (time.Time, error) {
	k := keyOf(f)
	c.mu.Lock()
	t, ok := c.made[k]
	c.mu.Unlock()
	if ok {
		return t, nil
	}
	h, err := c.header(ctx, f)
	if err != nil {
		return time.Time{}, err
	}
	t = time.UnixMilli(h.Timestamp).UTC()
	c.mu.Lock()
	c.made[k] = t
	c.mu.Unlock()
	return t, nil
}

// header reads f's header, and wants it to be f's.
func (c *hiddenCheck) header(ctx context.Context, f ltx.FileInfo) (ltx.Header, error) {
	var h ltx.Header
	if f.Size == 0 { // a store has no first byte of it to give
		return h, fmt.Errorf("lease: backup file %s (level %d) is empty: %w", span(f), f.Level, ErrShortBackupFile)
	}
	rc, err := c.rd.OpenLTXFile(ctx, f.Level, f.MinTXID, f.MaxTXID, 0, ltx.HeaderSize)
	if err != nil {
		return h, fmt.Errorf("lease: read when backup file %s (level %d) was made: %w", span(f), f.Level, err)
	}
	defer rc.Close()
	buf := make([]byte, ltx.HeaderSize)
	if n, err := io.ReadFull(rc, buf); err != nil {
		if f.Size > 0 && f.Size < ltx.HeaderSize && int64(n) == f.Size {
			return h, fmt.Errorf("lease: backup file %s (level %d) is %d bytes: %w", span(f), f.Level, f.Size, ErrShortBackupFile)
		}
		return h, fmt.Errorf("lease: read when backup file %s (level %d) was made: %w", span(f), f.Level, err)
	}
	err = h.UnmarshalBinary(buf)
	if err == nil {
		err = h.Validate()
	}
	if err == nil && (h.MinTXID != f.MinTXID || h.MaxTXID != f.MaxTXID || h.Timestamp <= 0) {
		err = fmt.Errorf("its header says %s-%s, made at %d", h.MinTXID, h.MaxTXID, h.Timestamp)
	}
	if err != nil {
		return h, fmt.Errorf("lease: backup file %s (level %d): %v: %w", span(f), f.Level, err, ErrNotABackupFile)
	}
	return h, nil
}

// listed is client as a restore should see it once its listing has been
// checked: the same listing, so what is restored is what was judged, and
// nothing is listed twice.
func listed(client litestream.ReplicaClient, infos []ltx.FileInfo) litestream.ReplicaClient {
	l := listedClient{ReplicaClient: client, infos: infos}
	if v3, ok := client.(litestream.ReplicaClientV3); ok {
		return listedV3{listedClient: l, ReplicaClientV3: v3}
	}
	return l
}

type listedClient struct {
	litestream.ReplicaClient
	infos []ltx.FileInfo
}

func (l listedClient) LTXFiles(ctx context.Context, level int, seek ltx.TXID, m bool) (ltx.FileIterator, error) {
	return (&pinnedLTX{infos: l.infos}).LTXFiles(ctx, level, seek, m)
}

type listedV3 struct {
	listedClient
	litestream.ReplicaClientV3
}
