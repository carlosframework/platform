package lease

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"
)

// The ways a listed copy is refused as a backup no restore can start from
// (#2053). Each wraps ErrNoRestorableBackup, so a caller that only needs
// "unusable" asks for that, and one that names the cause asks for these.
// ErrShortBackupFile and ErrMixedBackupFormats refuse a staged set that is
// damaged or ambiguous as a whole: an empty v0.3 snapshot in any
// generation refuses it, even one a restore would not have chosen.
var (
	// ErrNoChainStart: LTX files with no snapshot and no file starting at
	// TXID 1, or v0.3 WAL segments with no v0.3 snapshot.
	ErrNoChainStart = fmt.Errorf("%w: no snapshot or first file to restore from", ErrNoRestorableBackup)
	// ErrShortBackupFile: an LTX file listed shorter than an LTX header
	// and trailer, or a v0.3 snapshot listed empty. A floor, not the
	// decoder's minimum: the trial restore is what proves a file.
	ErrShortBackupFile = fmt.Errorf("%w: a file is too short to be a backup file", ErrNoRestorableBackup)
	// ErrMixedBackupFormats: LTX files and v0.3 files side by side, where
	// which one a restore reads depends on their times, not on which is
	// whole.
	ErrMixedBackupFormats = fmt.Errorf("%w: LTX files and litestream v0.3 files side by side", ErrNoRestorableBackup)
	// ErrChainGap: LTX files whose chain stops before the newest file,
	// so a restore can never reach it.
	ErrChainGap = fmt.Errorf("%w: a gap between its files", ErrNoRestorableBackup)
)

// litestreamGapWords is how litestream's CalcRestorePlan names a chain
// with a gap in it. It has no sentinel for one, so Restorable and
// confirmGap read the words, only ever from a plan over pinnedLTX, and
// TestLitestreamNamesAGapAsRestorableReadsIt fails the build the day a
// litestream upgrade rewords them.
const litestreamGapWords = "non-contiguous ltx files"

// plannerSaysGap reports whether err is in litestreamGapWords. Only an
// error from a plan over pinnedLTX (planOver) is known to be the
// planner's: anywhere else, confirm it with confirmGap.
func plannerSaysGap(err error) bool {
	return err != nil && strings.Contains(err.Error(), litestreamGapWords)
}

// planOver is litestream's restore plan for the newest copy over a
// listing, through pinnedLTX: it reads nothing but infos.
func planOver(ctx context.Context, infos []ltx.FileInfo) ([]*ltx.FileInfo, error) {
	return litestream.CalcRestorePlan(ctx, &pinnedLTX{infos: infos}, 0, time.Time{}, slog.Default())
}

// minLTXFileSize is Restorable's cheap floor for a listed LTX file, a
// header and a trailer: below the decoder's real minimum, so a file above
// it can still fail to decode. The trial restore is what proves a file.
const minLTXFileSize = ltx.HeaderSize + ltx.TrailerSize

// ListedCopy is what a listing alone says about the replica under a
// prefix: the recognised backup files in it, by format.
type ListedCopy struct {
	ltx           []ltx.FileInfo
	short         string // the first key listed too short to be a backup file
	v3WAL, v3Snap bool
}

// ClassifyListing reads objs (full keys under prefix, with their listed
// sizes) for recognised backup files: LTX files named as litestream names
// them at any level, and v0.3 snapshots and WAL segments under a
// generation id litestream accepts. Anything else is not a backup file.
func ClassifyListing(prefix string, objs map[string]MirrorObject) ListedCopy {
	var c ListedCopy
	for k, o := range objs {
		if pos, ok := parseLTXKey(prefix, k); ok {
			c.ltx = append(c.ltx, ltx.FileInfo{Level: pos.level, MinTXID: ltx.TXID(pos.min), MaxTXID: ltx.TXID(pos.max)})
			if o.Size < minLTXFileSize {
				c.noteShort(k)
			}
			continue
		}
		if rel, ok := strings.CutPrefix(k, prefix); ok && isV3BackupKey(rel) {
			if strings.Split(rel, "/")[2] == litestream.SnapshotsDirV3 {
				c.v3Snap = true
				if o.Size == 0 {
					c.noteShort(k)
				}
			} else {
				c.v3WAL = true
			}
		}
	}
	return c
}

func (c *ListedCopy) noteShort(k string) {
	if c.short == "" || k < c.short {
		c.short = k
	}
}

// HasBackup reports whether the listing holds any recognised backup file.
func (c ListedCopy) HasBackup() bool { return len(c.ltx) > 0 || c.v3WAL || c.v3Snap }

// Restorable judges the listed copy without reading a file: a cheap early
// refusal of a copy the listing alone shows to be damaged or ambiguous
// (#2053). It carries no safety claim. nil does not mean a restore will
// succeed: a file can be listed long enough and still not decode, and a
// v0.3 chain can miss a WAL index the listing does not look at. What
// proves a copy before anything is destroyed for it is a trial restore
// (ProveRestore). nil when the copy holds no recognised backup file, or
// when an LTX chain can be planned to its end from TXID 1, or v0.3 files
// include a snapshot. Otherwise one of ErrShortBackupFile,
// ErrMixedBackupFormats, ErrNoChainStart or ErrChainGap, each an
// ErrNoRestorableBackup. A planning error of any other kind is returned
// as it is, never nil.
func (c ListedCopy) Restorable(ctx context.Context) error {
	switch {
	case c.short != "":
		return fmt.Errorf("%s: %w", c.short, ErrShortBackupFile)
	case len(c.ltx) > 0 && (c.v3WAL || c.v3Snap):
		return ErrMixedBackupFormats
	case len(c.ltx) == 0:
		if c.v3WAL && !c.v3Snap {
			return fmt.Errorf("v0.3 WAL segments and no v0.3 snapshot: %w", ErrNoChainStart)
		}
		return nil
	}
	infos, err := planOver(ctx, c.ltx)
	switch {
	case errors.Is(err, litestream.ErrTxNotAvailable), err == nil && len(infos) == 0:
		return fmt.Errorf("%d LTX files: %w", len(c.ltx), ErrNoChainStart)
	case plannerSaysGap(err):
		return fmt.Errorf("%v: %w", err, ErrChainGap)
	case err != nil:
		return fmt.Errorf("lease: plan a restore from a listing: %w", err)
	case infos[0].MinTXID != 1:
		// The planner starts from the newest snapshot whatever TXID it
		// starts at; one that does not start at 1 is not a whole database.
		return fmt.Errorf("the plan starts at TXID %s: %w", infos[0].MinTXID, ErrNoChainStart)
	}
	return nil
}
