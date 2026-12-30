package lease

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/hafresh"
)

// The way past a wrong refusal (#2137). The hidden-files check compares times,
// so a clock that was set back around a snapshot makes a healthy backup look
// like two boxes' work, and every start from it is refused. No start gets past
// that. `carlos ops allow-start` shows what the backup holds and the two
// databases it gives: with that snapshot, and without it. What to do then is for
// the platform's engineers (docs/refused-backup-runbook.md). Nothing here writes
// to a backup, and nothing here decides that a start is safe.

// RefusedStart is a start of the backup that would be refused.
type RefusedStart struct {
	Why     *HiddenError
	LeftOut []ltx.FileInfo
	// To is the transaction it would end at. First is the first start into a
	// storage generation, which ends at the newest upload (PlanStart), also
	// where a snapshot goes further.
	To    ltx.TXID
	First bool
	// Found is what the files say about who wrote them, a line each (whoWrote).
	Found []string
}

// RefusedBackup is a backup with the starts of it that would be refused, none
// when there are none. There are two only when a file went further than the
// uploads as the backup was listed, which Ahead asks again.
type RefusedBackup struct {
	Empty  bool
	Starts []RefusedStart

	client litestream.ReplicaClient
	infos  []ltx.FileInfo
	last   ltx.FileInfo // the last file of the newest copy
}

// ReadRefusedStarts asks whether a start from client would be refused for newer
// files it leaves out, and reads what an operator needs to decide. It writes
// nothing. A backup that was listed is returned with an error too: Short and
// Ahead need no more.
func ReadRefusedStarts(ctx context.Context, client litestream.ReplicaClient) (*RefusedBackup, error) {
	infos, err := listDated(ctx, client)
	if err != nil {
		return nil, fmt.Errorf("lease: list the replica to check a restore: %w", err)
	}
	return refusedStarts(ctx, client, infos)
}

func refusedStarts(ctx context.Context, client litestream.ReplicaClient, infos []ltx.FileInfo) (*RefusedBackup, error) {
	b := &RefusedBackup{Empty: len(infos) == 0, client: client, infos: infos}
	if b.Empty {
		return b, nil
	}
	for _, f := range infos {
		if f.Size < minLTXFileSize { // also one no restore would use
			return b, fmt.Errorf("backup file %s (level %d) is %d bytes: %w", span(f), f.Level, f.Size, ErrShortBackupFile)
		}
	}
	newest, err := litestream.CalcRestorePlan(ctx, &pinnedLTX{infos: infos}, 0, time.Time{}, slog.Default())
	if err != nil {
		return b, fmt.Errorf("%w: it gives no database at all: %w", ErrNoRestorableBackup, err)
	}
	b.last = *newest[len(newest)-1]
	for _, to := range []ltx.TXID{0, lastUpload(infos)} {
		s := RefusedStart{To: to, First: to != 0}
		err := checkListed(ctx, client, infos, to)
		if err == nil {
			continue
		} else if !errors.As(err, &s.Why) {
			return b, err
		}
		plan, err := litestream.CalcRestorePlan(ctx, &pinnedLTX{infos: infos}, to, time.Time{}, slog.Default())
		if err != nil {
			return b, err
		}
		if s.To = plan[len(plan)-1].MaxTXID; len(b.Starts) == 1 && b.Starts[0].To == s.To {
			continue // the same restore
		}
		s.LeftOut = s.Why.leftOut
		if s.Found, err = whoWrote(ctx, client, infos, s.Why); err != nil {
			return b, err
		}
		b.Starts = append(b.Starts, s)
	}
	return b, nil
}

// Room is how many bytes Restore and RestoreWithout need.
func (b *RefusedBackup) Room(ctx context.Context) (uint64, error) {
	h, err := (&hiddenCheck{rd: b.client}).header(ctx, b.last)
	return 2 * uint64(h.Commit) * uint64(h.PageSize), err
}

// Restore makes the newest copy, whatever it leaves out.
func (b *RefusedBackup) Restore(ctx context.Context, file string) error {
	_, err := restoreHeld(ctx, listed(b.client, b.infos), b.client, file, b.last.MaxTXID)
	return err
}

// RestoreWithout makes the newest copy that uses neither the snapshots which
// leave files out nor a later one: what a start would use once they are taken out of the backup.
// It can't always be made, and it is an error if that start would be refused too.
func (b *RefusedBackup) RestoreWithout(ctx context.Context, file string) error {
	infos := slices.Clone(b.infos)
	for _, s := range b.Starts {
		infos = slices.DeleteFunc(infos, func(f ltx.FileInfo) bool {
			return f.Level == litestream.SnapshotLevel && f.MaxTXID >= s.Why.Base.MaxTXID
		})
	}
	without, err := refusedStarts(ctx, b.client, infos)
	if err != nil {
		return err
	}
	if without.Empty {
		return fmt.Errorf("%w: it holds nothing else", ErrNoRestorableBackup)
	}
	if len(without.Starts) > 0 {
		return fmt.Errorf("that start would be refused as well: %w", without.Starts[0].Why)
	}
	return without.Restore(ctx, file)
}

// Short is the last clean stop that lock tells of and the newest upload, if the
// backup ends before that stop: uploads are missing then.
func (b *RefusedBackup) Short(lock hafresh.View) (stop, upload ltx.TXID, short bool) {
	stop, upload = ltx.TXID(lock.TakeBound()), lastUpload(b.infos)
	return stop, upload, stop > upload
}

// Ahead is the file that goes furthest, if that is further than every upload.
// It asks a second listing by itself, for uploads that arrived meanwhile: what
// that doesn't reach either is missing, or a running
// instance has still to make them. The first start into a storage generation
// ends at the newest upload, and what only that file holds would be left out.
func (b *RefusedBackup) Ahead(ctx context.Context) (f ltx.FileInfo, upload ltx.TXID, ahead bool, err error) {
	if f, upload = furthest(b.infos); f.MaxTXID > upload {
		now, err := listDated(ctx, b.client)
		if err != nil {
			return f, upload, false, err
		}
		g, newest := furthest(now)
		if upload = newest; g.MaxTXID > f.MaxTXID {
			f = g // else the first listing's, also where it has gone since
		}
	}
	return f, upload, f.MaxTXID > upload, nil
}

func furthest(infos []ltx.FileInfo) (f ltx.FileInfo, upload ltx.TXID) {
	for _, i := range infos {
		if i.MaxTXID > f.MaxTXID {
			f = i
		}
	}
	return f, lastUpload(infos)
}

func lastUpload(infos []ltx.FileInfo) (hi ltx.TXID) {
	for _, f := range infos {
		if f.Level == 0 {
			hi = max(hi, f.MaxTXID)
		}
	}
	return hi
}

// whoWrote says what the uploads from the first one left out on, the snapshot
// and the other files listed beside them show about which running database wrote
// them. An upload's header names the write-ahead log it was copied from (two salts, which
// a new process and another box each take at random) and the stretch of it that
// it holds, and a snapshot's names where it stopped reading. A merged file says
// neither. These are facts for a person: a late upload can have replaced
// another box's, and one that never arrived leaves nothing at all, so files that
// go on from one another don't show that one box wrote everything.
func whoWrote(ctx context.Context, rd ReplicaReader, infos []ltx.FileInfo, h *HiddenError) ([]string, error) {
	first := h.leftOut[0].MinTXID
	for _, f := range h.leftOut {
		first = min(first, f.MinTXID)
	}
	since := h.BaseMade
	if h.Base.CreatedAt.Before(since) {
		since = h.Base.CreatedAt
	}
	since = since.Truncate(time.Second)
	c := &hiddenCheck{rd: rd}
	var uploads, merged []ltx.FileInfo
	for _, f := range infos {
		switch {
		case f.Level == 0 && f.MaxTXID >= first:
			uploads = append(uploads, f)
		case f.Level > 0 && keyOf(f) != keyOf(h.Base) && !f.CreatedAt.Before(since):
			merged = append(merged, f)
		}
	}
	slices.SortFunc(uploads, func(a, b ltx.FileInfo) int { return cmp.Compare(a.MaxTXID, b.MaxTXID) })
	snapshot, err := c.header(ctx, h.Base)
	if err != nil {
		return nil, err
	}
	var found []string
	ended := "the upload of its number is not there"
	for i := 0; i < len(uploads); {
		start, how := i, ""
		from, err := c.header(ctx, uploads[i])
		if err != nil {
			return nil, err
		}
		if i > 0 {
			prev, err := c.header(ctx, uploads[i-1])
			if err != nil {
				return nil, err
			}
			switch {
			case from.MinTXID <= prev.MaxTXID:
				how = ", OVERLAPS the one before"
			case from.MinTXID != prev.MaxTXID+1:
				how = ", after a gap in the numbers"
			case !namesLog(prev) || !namesLog(from):
				how = ", and nothing says whether it goes on from the one before"
			case goesOn(prev, from):
				how = ", goes on from the one before: the log began again"
			default:
				how = ", DOES NOT GO ON from the one before: the app was started again, its log was cut, or another box wrote it"
			}
		}
		last := from
		for i++; ; i++ {
			if last.MaxTXID == h.Base.MaxTXID {
				ended = "that is where the upload of its number ends"
				if !namesLog(snapshot) || !namesLog(last) {
					ended = "nothing says whether that is where the upload of its number ends"
				} else if !sameLog(snapshot, last) || snapshot.WALOffset+snapshot.WALSize != last.WALOffset+last.WALSize {
					ended = "that is NOT where the upload of its number ends"
				}
			}
			if i == len(uploads) {
				break
			}
			u, err := c.header(ctx, uploads[i])
			if err != nil {
				return nil, err
			}
			if !namesLog(u) || !sameLog(last, u) || !goesOn(last, u) || u.MinTXID != last.MaxTXID+1 {
				break
			}
			last = u
		}
		found = append(found, fmt.Sprintf("uploads %s to %s, %d files made %s to %s: %s%s", from.MinTXID, last.MaxTXID, i-start,
			made(from), made(last), logName(from), how))
	}
	if len(uploads) == 0 {
		found = append(found, "no upload from "+first.String()+" on is there")
	}
	found = append(found, fmt.Sprintf("the snapshot, made %s: %s, read to byte %d; %s", made(snapshot), logName(snapshot), snapshot.WALOffset+snapshot.WALSize, ended))
	for _, f := range merged {
		u, err := c.header(ctx, f)
		if err != nil {
			return nil, err
		}
		if f.Level == litestream.SnapshotLevel {
			found = append(found, fmt.Sprintf("another snapshot, %s, made %s: %s, read to byte %d", span(f), made(u), logName(u), u.WALOffset+u.WALSize))
			continue
		}
		found = append(found, fmt.Sprintf("a merged file: %s (level %d), stored %s, its last upload made %s. Nothing says whose uploads it holds", span(f), f.Level, stamp(f.CreatedAt), made(u)))
	}
	return found, nil
}

func made(h ltx.Header) string { return stamp(time.UnixMilli(h.Timestamp)) }

func namesLog(h ltx.Header) bool { return h.WALSalt1 != 0 || h.WALSalt2 != 0 }

func logName(h ltx.Header) string {
	if !namesLog(h) {
		return "names no log"
	}
	return fmt.Sprintf("log %08x-%08x", h.WALSalt1, h.WALSalt2)
}

func sameLog(a, b ltx.Header) bool { return a.WALSalt1 == b.WALSalt1 && a.WALSalt2 == b.WALSalt2 }

// goesOn says that u starts where prev ended: in the same log, or at the start
// of it once SQLite had begun it again, which adds one to the first salt.
func goesOn(prev, u ltx.Header) bool {
	if sameLog(prev, u) {
		return u.WALOffset == prev.WALOffset+prev.WALSize
	}
	return u.WALSalt1 == prev.WALSalt1+1 && u.WALOffset == litestream.WALHeaderSize
}

// SetAside is the folder of the data bucket for a backup copied by hand.
const SetAside = "set-aside/"

// ErrNotWhole: the copy was compared, and it lacks something.
var ErrNotWhole = errors.New("the copy isn't whole")

// CopyIsWhole asks whether copied, a folder under SetAside, holds every file of
// the backup at prefix, and says how many it holds that the backup doesn't (any
// more). It goes by name and size: a file copied in parts has another entity
// tag, so what is in them isn't compared. It reads two listings and nothing
// else. lock.json goes on changing, so it has only to be there with something
// in it. The files b was judged by count too, where the backup has lost them since.
func (b *RefusedBackup) CopyIsWhole(ctx context.Context, bucket, prefix, copied, region string) (files, more int, err error) {
	copied = strings.TrimSuffix(strings.TrimPrefix(copied, "s3://"+bucket+"/"), "/") + "/"
	if name, ok := strings.CutPrefix(copied, SetAside); !ok || name == "" || name == "/" {
		return 0, 0, fmt.Errorf("the copy has to be a folder under s3://%s/%s, not %s", bucket, SetAside, copied)
	}
	s3, err := NewS3Mirror(ctx, region, region)
	if err != nil {
		return 0, 0, err
	}
	prefix = strings.TrimSuffix(prefix, "/") + "/"
	was, err := s3.List(ctx, bucket, prefix)
	if err != nil {
		return 0, 0, err
	}
	now := len(was)
	for _, f := range b.infos {
		key := fmt.Sprintf("%s%04x/%s", prefix, f.Level, ltx.FormatFilename(f.MinTXID, f.MaxTXID))
		if _, ok := was[key]; !ok {
			was[key] = MirrorObject{Size: f.Size}
		}
	}
	is, err := s3.List(ctx, bucket, copied)
	if err != nil {
		return 0, 0, err
	}
	var missing []string
	for key, f := range was {
		name := strings.TrimPrefix(key, prefix)
		if c, ok := is[copied+name]; !ok || c.Size != f.Size && (name != "lock.json" || c.Size == 0) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return len(was), 0, fmt.Errorf("%w: s3://%s/%s lacks %d of the backup's %d files, or has them in another size, %s for one", ErrNotWhole, bucket, copied, len(missing), len(was), slices.Min(missing))
	}
	return len(was), len(is) - now, nil
}

// DatabaseCode names the database at path by all that is in it. It is short, for
// two people to compare.
func DatabaseCode(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)[:8]), nil
}
