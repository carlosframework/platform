package lease

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/replicagen"
)

// The start of a new generation (spec 2026-11-12 region HA storage
// generations, §4 steps 3-4, invariant G3): list the predecessor G, plan
// a restore ending exactly at G's newest L0 TXID T, and copy those exact
// object versions under the new generation's prefix. A write into G after
// the listing never reaches the copy.

// maxCopyBytes is the single-part CopyObject limit. A planned file above it
// refuses the take (multipart copy is a follow-up).
const maxCopyBytes int64 = 5 << 30

// copyParallel bounds the copies in flight.
const copyParallel = 8

// Refusal reasons: each refuses the wake and raises the suspect-holder page.
const (
	RefuseNoL0               = "no_l0"                 // G holds no L0 file and is not an empty first generation
	RefuseNoPlanToL0         = "no_plan_to_l0"         // no plan over files at most T reaches T
	RefuseCleanMarkerAboveL0 = "clean_marker_above_l0" // G's clean marker records a TXID above T
	RefuseEmptyPlanWithData  = "empty_plan_with_data"  // no plan files while G holds LTX files
	RefuseFileOver5GiB       = "file_over_5gib"        // a planned file exceeds the single-part copy limit
	RefuseHeadMissing        = "head_missing"          // no head.json and no root LTX file, but g-* subtrees under the location
	RefuseV3Backup           = "v03_backup"            // no head.json and no root LTX file, but litestream v0.3 backup files at the root
)

// StartRefusal is a take that must not start a generation from G: the
// state is not one a copy can be proved correct for, and an operator
// restores by hand. A failed listing or copy is an ordinary error instead.
type StartRefusal struct{ Reason string }

func (r *StartRefusal) Error() string { return "lease: generation start refused: " + r.Reason }

func refuse(reason, format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{&StartRefusal{Reason: reason}}, args...)...)
}

// PlannedFile is one exact object version of G the start copies.
type PlannedFile struct {
	Level     int
	Min, Max  uint64
	Key       string // the source key under G's prefix
	VersionID string
	Size      int64
}

// StartPlan is what a new generation starts from: G (From), the TXID the
// copy ends at (T), and the files to copy in restore order. Empty is a
// start with nothing to copy, T 0: an empty first generation, or (no
// head.json) a root that never uploaded and holds no g-* subtree.
type StartPlan struct {
	From  string
	T     uint64
	Files []PlannedFile
	Empty bool
}

// PlanStart lists the current generation G (head.Generation, or the root
// generation when no head was found) and plans its successor's start at
// G's newest L0 TXID. cleanTXID is the TXID G's clean release marker
// records, 0 when there is none. It makes exactly one ListVersions call
// and no other request. A failed listing is an error; a state the start
// rule cannot copy is a *StartRefusal.
func PlanStart(ctx context.Context, vs VersionedStore, bucket, loc string, head Head, headFound bool, cleanTXID uint64) (StartPlan, error) {
	if loc == "" || strings.HasSuffix(loc, "/") {
		return StartPlan{}, fmt.Errorf("lease: plan start: bad location %q", loc)
	}
	from := replicagen.Root
	if headFound {
		if head.Generation == replicagen.Root || !replicagen.Valid(head.Generation) {
			return StartPlan{}, fmt.Errorf("lease: plan start: head.json names generation %q", head.Generation)
		}
		from = head.Generation
	}
	prefix := replicagen.Prefix(loc, from)
	listed, err := vs.ListVersions(ctx, bucket, prefix)
	if err != nil {
		return StartPlan{}, fmt.Errorf("lease: plan start: list %s: %w", prefix, err)
	}
	files := map[ltxPos]ObjectVersion{}
	// subtrees: with no head the listing is the whole location, and any
	// entry under a g-* directory (current or not) means generations were
	// written here once.
	// v3: a current litestream v0.3 snapshot or WAL segment at the root,
	// which this plan cannot copy and an empty start would hide (#2053).
	subtrees, v3 := false, false
	for _, v := range listed {
		if !headFound {
			if rel, ok := strings.CutPrefix(v.Key, prefix); ok {
				if dir, _, ok := strings.Cut(rel, "/"); ok && strings.HasPrefix(dir, "g-") {
					subtrees = true
				}
				if v.IsLatest && !v.DeleteMarker && isV3BackupKey(rel) {
					v3 = true
				}
			}
		}
		if !v.IsLatest || v.DeleteMarker {
			continue
		}
		if pos, ok := parseLTXKey(prefix, v.Key); ok {
			files[pos] = v
		}
	}

	var T uint64
	for pos := range files {
		if pos.level == 0 && pos.max > T {
			T = pos.max
		}
	}
	if T == 0 {
		if len(files) == 0 && !headFound {
			// No head.json and no root LTX file. Without g-* subtrees this
			// is a replica that never uploaded: a fresh start, as an empty
			// replica boots fresh today. With them, head.json is missing
			// from a generations host: never guess which one is current.
			if subtrees {
				return StartPlan{}, refuse(RefuseHeadMissing, "%s has no head.json and no root LTX file, but generation subtrees", loc)
			}
			// v0.3 backup files are a backup an empty successor cannot
			// prove absent: never start it empty over them.
			if v3 {
				return StartPlan{}, refuse(RefuseV3Backup, "%s has no head.json and no root LTX file, but litestream v0.3 backup files", loc)
			}
			if cleanTXID > 0 {
				return StartPlan{}, refuse(RefuseCleanMarkerAboveL0, "%s is empty but its clean marker records TXID %d", from, cleanTXID)
			}
			return StartPlan{From: from, Empty: true}, nil
		}
		if len(files) == 0 && headFound && head.StartTXID == 0 && head.Predecessor == "" {
			if cleanTXID > 0 {
				return StartPlan{}, refuse(RefuseCleanMarkerAboveL0, "%s is empty but its clean marker records TXID %d", from, cleanTXID)
			}
			return StartPlan{From: from, Empty: true}, nil
		}
		return StartPlan{}, refuse(RefuseNoL0, "%s holds %d LTX files and no L0", from, len(files))
	}
	if cleanTXID > T {
		return StartPlan{}, refuse(RefuseCleanMarkerAboveL0, "%s: clean marker TXID %d, newest L0 %d", from, cleanTXID, T)
	}

	client := &pinnedLTX{}
	for pos, v := range files {
		if pos.max <= T {
			client.infos = append(client.infos, ltx.FileInfo{Level: pos.level, MinTXID: ltx.TXID(pos.min),
				MaxTXID: ltx.TXID(pos.max), Size: v.Size, CreatedAt: v.LastModified})
		}
	}
	infos, err := litestream.CalcRestorePlan(ctx, client, ltx.TXID(T), time.Time{}, slog.Default())
	switch {
	case errors.Is(err, litestream.ErrTxNotAvailable):
		return StartPlan{}, refuse(RefuseNoPlanToL0, "%s: no plan reaches its newest L0 %d", from, T)
	case err != nil:
		return StartPlan{}, fmt.Errorf("lease: plan start: plan %s to %d: %w", from, T, err)
	case len(infos) == 0:
		return StartPlan{}, refuse(RefuseEmptyPlanWithData, "%s: an empty plan over %d LTX files", from, len(files))
	case uint64(infos[len(infos)-1].MaxTXID) != T:
		return StartPlan{}, refuse(RefuseNoPlanToL0, "%s: the plan ends at %d, its newest L0 at %d", from, infos[len(infos)-1].MaxTXID, T)
	}

	plan := StartPlan{From: from, T: T}
	add := func(pos ltxPos) {
		v := files[pos]
		plan.Files = append(plan.Files, PlannedFile{Level: pos.level, Min: pos.min, Max: pos.max, Key: v.Key, VersionID: v.VersionID, Size: v.Size})
	}
	for _, info := range infos {
		add(ltxPos{level: info.Level, min: uint64(info.MinTXID), max: uint64(info.MaxTXID)})
	}
	if last := plan.Files[len(plan.Files)-1]; last.Level != 0 {
		// The L0 file ending at T: Litestream reads its replica position
		// from L0, so the new generation must hold it. Of several, the
		// shortest.
		var l0 *ltxPos
		for pos := range files {
			if pos.level == 0 && pos.max == T && (l0 == nil || pos.min > l0.min) {
				p := pos
				l0 = &p
			}
		}
		add(*l0)
	}
	for _, f := range plan.Files {
		if f.Size > maxCopyBytes {
			return StartPlan{}, refuse(RefuseFileOver5GiB, "%s is %d bytes", f.Key, f.Size)
		}
	}
	return plan, nil
}

// CopyStart copies every planned file, by its exact version id, to the
// same level and name under generation to's prefix, create-only, with at
// most eight copies in flight. The first failure cancels the copies not
// yet done and is returned. An Empty plan copies nothing.
func CopyStart(ctx context.Context, vs VersionedStore, bucket, loc string, p StartPlan, to string) error {
	if to == replicagen.Root || !replicagen.Valid(to) || to == p.From {
		return fmt.Errorf("lease: copy start: bad destination generation %q", to)
	}
	if loc == "" || strings.HasSuffix(loc, "/") {
		return fmt.Errorf("lease: copy start: bad location %q", loc)
	}
	if p.Empty {
		return nil
	}
	if len(p.Files) == 0 {
		return errors.New("lease: copy start: a plan with no files that is not empty")
	}
	for _, f := range p.Files {
		if f.Size > maxCopyBytes {
			return refuse(RefuseFileOver5GiB, "%s is %d bytes", f.Key, f.Size)
		}
	}
	dst := replicagen.Prefix(loc, to)
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg    sync.WaitGroup
		once  sync.Once
		first error
		sem   = make(chan struct{}, copyParallel)
	)
send:
	for _, f := range p.Files {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			break send
		}
		wg.Add(1)
		go func(f PlannedFile) {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			key := dst + ltxRel(f.Level, f.Min, f.Max)
			if _, _, err := vs.CopyVersion(ctx, bucket, f.Key, f.VersionID, bucket, key, true); err != nil {
				once.Do(func() {
					first = fmt.Errorf("lease: copy start: %s@%s -> %s: %w", f.Key, f.VersionID, key, err)
					cancel()
				})
			}
		}(f)
	}
	wg.Wait()
	if first != nil {
		return first
	}
	return parent.Err()
}

// ltxPos is an LTX file's place: its level and TXID range.
type ltxPos struct {
	level    int
	min, max uint64
}

// ltxRel is an LTX file's key below a generation prefix, as Litestream's
// S3 client writes it: a four-digit hex level directory and the file name.
func ltxRel(level int, min, max uint64) string {
	return fmt.Sprintf("%04x/%s", level, ltx.FormatFilename(ltx.TXID(min), ltx.TXID(max)))
}

// parseLTXKey reads key as `<prefix><level>/<min>-<max>.ltx` in exactly
// Litestream's form, level 0 to SnapshotLevel and 1 <= min <= max.
// Anything else (lock.json, head.json, files/, another generation's
// subtree, a stray object) is not an LTX file of this generation.
func parseLTXKey(prefix, key string) (ltxPos, bool) {
	rel, ok := strings.CutPrefix(key, prefix)
	if !ok {
		return ltxPos{}, false
	}
	dir, name, ok := strings.Cut(rel, "/")
	if !ok || len(dir) != 4 || strings.Contains(name, "/") {
		return ltxPos{}, false
	}
	level, err := strconv.ParseUint(dir, 16, 16)
	if err != nil || level > litestream.SnapshotLevel || fmt.Sprintf("%04x", level) != dir {
		return ltxPos{}, false
	}
	min, max, err := ltx.ParseFilename(name)
	if err != nil || min == 0 || min > max || ltx.FormatFilename(min, max) != name {
		return ltxPos{}, false
	}
	return ltxPos{level: int(level), min: uint64(min), max: uint64(max)}, true
}

// isV3BackupKey reports whether rel, a key relative to a replica's root,
// is a litestream v0.3 snapshot or WAL segment: generations/<id>/snapshots/
// <index>.snapshot.lz4 or generations/<id>/wal/<index>_<offset>.wal.lz4,
// named as litestream's own parsers accept them. Anything else under
// generations/ is not a backup file.
func isV3BackupKey(rel string) bool {
	parts := strings.Split(rel, "/")
	if len(parts) != 4 || parts[0] != litestream.GenerationsDirV3 || !litestream.IsGenerationIDV3(parts[1]) {
		return false
	}
	switch parts[2] {
	case litestream.SnapshotsDirV3:
		_, err := litestream.ParseSnapshotFilenameV3(parts[3])
		return err == nil
	case litestream.WALDirV3:
		_, _, err := litestream.ParseWALSegmentFilenameV3(parts[3])
		return err == nil
	}
	return false
}

// pinnedLTX is a ReplicaClient over a fixed set of listed files, for
// planning only: it serves listings and never opens, writes or deletes.
type pinnedLTX struct{ infos []ltx.FileInfo }

func (*pinnedLTX) Type() string               { return "generation-start" }
func (*pinnedLTX) Init(context.Context) error { return nil }
func (*pinnedLTX) SetLogger(*slog.Logger)     {}

func (c *pinnedLTX) LTXFiles(_ context.Context, level int, seek ltx.TXID, _ bool) (ltx.FileIterator, error) {
	var out []*ltx.FileInfo
	for i := range c.infos {
		if c.infos[i].Level == level && c.infos[i].MinTXID >= seek {
			info := c.infos[i] // a copy: the iterator sorts in place
			out = append(out, &info)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MinTXID < out[j].MinTXID })
	return ltx.NewFileInfoSliceIterator(out), nil
}

var errPlanOnly = errors.New("lease: the generation start client only plans")

func (*pinnedLTX) OpenLTXFile(context.Context, int, ltx.TXID, ltx.TXID, int64, int64) (io.ReadCloser, error) {
	return nil, fmt.Errorf("%w: %w", errPlanOnly, os.ErrNotExist)
}
func (*pinnedLTX) WriteLTXFile(context.Context, int, ltx.TXID, ltx.TXID, io.Reader) (*ltx.FileInfo, error) {
	return nil, errPlanOnly
}
func (*pinnedLTX) DeleteLTXFiles(context.Context, []*ltx.FileInfo) error { return errPlanOnly }
func (*pinnedLTX) DeleteAll(context.Context) error                       { return errPlanOnly }
