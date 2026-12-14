//go:build linux

package ops

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/superfly/ltx"
	"golang.org/x/sys/unix"
)

// No SQLite connection on the live side. SQLite can create or change
// sidecars even on a read-only open. Run only after an absent lease on a
// fixed local home. Check identity and changes again before using a result.
type imageFile struct {
	f    *os.File
	stat unix.Stat_t
}

type imageSource struct {
	db, wal, shm imageFile
	index        [96]byte
}

func (s *imageSource) close() {
	for _, f := range []*os.File{s.db.f, s.wal.f, s.shm.f} {
		if f != nil {
			f.Close()
		}
	}
}

func (f imageFile) same(other imageFile) bool {
	a, b := f.stat, other.stat
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Size == b.Size && a.Mtim == b.Mtim && a.Ctim == b.Ctim
}

func imageOpen(path string, target *imageFile) bool {
	f, absent, err := instancefs.OpenBeneathOrAbsent(filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return false
	}
	if absent {
		return true
	}
	target.f = f
	return unix.Fstat(int(f.Fd()), &target.stat) == nil && target.stat.Nlink == 1
}

func (s *imageSource) open(path string) string {
	if !imageOpen(path, &s.db) || s.db.f == nil || !imageOpen(path+"-wal", &s.wal) || !imageOpen(path+"-shm", &s.shm) {
		return imageUnreadable
	}
	var journal imageFile
	if !imageOpen(path+"-journal", &journal) {
		if journal.f != nil {
			journal.f.Close()
		}
		return imageUnreadable
	}
	if journal.f != nil {
		journal.f.Close()
		return imageInvalid
	}
	if s.shm.f != nil {
		// Query, never acquire, the writer, checkpoint and recovery locks.
		// F_GETLK cannot see this process's own locks. The nightly
		// service runs apart from the app and any external importer.
		lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart, Start: 120, Len: 3}
		if unix.FcntlFlock(s.shm.f.Fd(), unix.F_GETLK, &lk) != nil || lk.Type != unix.F_UNLCK {
			return imageChanged
		}
		if _, err := s.shm.f.ReadAt(s.index[:], 0); err != nil {
			return imageInvalid
		}
	}
	return ""
}

func (s *imageSource) stable(path string) bool {
	var after imageSource
	defer after.close()
	return after.open(path) == "" && s.db.same(after.db) && s.wal.same(after.wal) && s.shm.same(after.shm) && s.index == after.index
}

func compareSleeping(ctx context.Context, live, restored string, start time.Time) imageResult {
	var s imageSource
	defer s.close()
	if why := s.open(live); why != "" {
		return imageResult{state: why}
	}
	var last time.Time
	for _, f := range []imageFile{s.db, s.wal} {
		if f.f == nil {
			continue
		}
		m := time.Unix(f.stat.Mtim.Unix())
		if !m.Before(start) || !time.Unix(f.stat.Ctim.Unix()).Before(start) {
			return imageResult{state: imageChanged}
		}
		if m.After(last) {
			last = m
		}
	}
	var h [100]byte
	if _, err := s.db.f.ReadAt(h[:], 0); err != nil || string(h[:16]) != "SQLite format 3\x00" || !validSQLiteHeader(h, s.db.stat.Size) || h[18] != h[19] || (h[18] != 1 && h[18] != 2) {
		return imageResult{state: imageInvalid}
	}
	page := int64(binary.BigEndian.Uint16(h[16:18]))
	if page == 1 {
		page = 65536
	}
	pages, overlay, reason := s.committed(ctx, page, h[18] == 2)
	if reason != "" {
		return imageResult{state: reason}
	}
	// A larger physical file may include uncommitted/trailing pages.
	// Use a valid declared extent only for the main-only case.
	if len(overlay) == 0 && bytes.Equal(h[24:28], h[92:96]) {
		if n := binary.BigEndian.Uint32(h[28:32]); n != 0 {
			pages = int64(n)
		}
	}
	f, err := os.Open(restored)
	if err != nil {
		return imageResult{state: imageUnreadable}
	}
	defer f.Close()
	result := s.compare(ctx, f, page, pages, overlay)
	if !s.stable(live) {
		return imageResult{state: imageChanged}
	}
	// Keep only the stamps through the closing record and staging reads.
	// The deferred close releases every descriptor before returning.
	return imageResult{state: result, last: last, device: uint64(s.db.stat.Dev), inode: s.db.stat.Ino,
		unchanged: func() bool { return s.stable(live) }}
}

// The native WAL index publishes the committed boundary. An old WAL
// tail can contain obsolete frames or an uncommitted transaction. Verify
// every frame through mxFrame against the salts and rolling checksums.
// A damaged index or a missing commit is not evidence of a difference.
func (s *imageSource) committed(ctx context.Context, page int64, walMode bool) (int64, map[uint32]int64, string) {
	idx := s.index[:48]
	u := binary.NativeEndian.Uint32
	if s.shm.f != nil {
		a, b := litestream.WALChecksum(binary.NativeEndian, 0, 0, idx[:40])
		if !bytes.Equal(idx, s.index[48:]) || u(idx) != 3007000 || idx[12] != 1 || a != u(idx[40:]) || b != u(idx[44:]) {
			return 0, nil, imageInvalid
		}
	}
	n := int64(u(idx[16:]))
	if s.wal.stat.Size == 0 {
		if n != 0 {
			return 0, nil, imageInvalid
		}
		return s.db.stat.Size / page, nil, ""
	}
	if !walMode || s.shm.f == nil || n == 0 || int64(binary.NativeEndian.Uint16(idx[14:])) != (page&65535|page>>16) || 32+n*(24+page) > s.wal.stat.Size {
		return 0, nil, imageInvalid
	}
	// Bound both the frame map and the amount scanned on a bad input.
	if n > 1<<20 || n*(page+24) > 1<<30 {
		return 0, nil, imageLimit
	}
	r, err := litestream.NewWALReader(s.wal.f, slog.Default())
	if err != nil || int64(r.PageSize()) != page {
		return 0, nil, imageInvalid
	}
	m := make(map[uint32]int64)
	buf := make([]byte, page)
	var commit uint32
	for i := int64(0); i < n; i++ {
		if ctx.Err() != nil {
			return 0, nil, imageLimit
		}
		pg, c, err := r.ReadFrame(ctx, buf)
		if err != nil || pg == 0 {
			return 0, nil, imageInvalid
		}
		m[pg] = r.Offset() + 24
		commit = c
	}
	var frame [24]byte
	if _, err := s.wal.f.ReadAt(frame[:], r.Offset()); err != nil || commit == 0 || commit != u(idx[20:]) ||
		!bytes.Equal(frame[8:16], idx[32:40]) || binary.BigEndian.Uint32(frame[16:]) != u(idx[24:]) || binary.BigEndian.Uint32(frame[20:]) != u(idx[28:]) {
		return 0, nil, imageInvalid
	}
	// A valid later commit whose publication is uncertain is inconclusive.
	// An ordinary obsolete tail has different salts.
	if _, _, err := r.ReadFrame(ctx, buf); !errors.Is(err, io.EOF) {
		return 0, nil, imageChanged
	}
	return int64(commit), m, ""
}

// Compare chunks, overlaying only committed pages. Like LTX's
// DecodeDatabaseTo, treat the SQLite lock-byte page as zero. Nothing
// proportional to database size is stored in memory or on disk.
func (s *imageSource) compare(ctx context.Context, f *os.File, page, pages int64, overlay map[uint32]int64) string {
	const chunk = 1 << 20
	size := page * pages
	if size > 16<<30 || size > s.db.stat.Size+int64(len(overlay))*page {
		return imageLimit
	}
	fi, err := f.Stat()
	if err != nil {
		return imageUnreadable
	}
	// A growing database must supply all pages past the main extent.
	for pg := s.db.stat.Size/page + 1; pg <= pages; pg++ {
		if _, ok := overlay[uint32(pg)]; !ok && uint32(pg) != ltx.LockPgno(uint32(page)) {
			return imageInvalid
		}
	}
	if fi.Size() != size {
		return imageDiffers
	}
	a, b := make([]byte, chunk), make([]byte, chunk)
	lock := ltx.LockPgno(uint32(page))
	for off := int64(0); off < size; off += chunk {
		if ctx.Err() != nil {
			return imageLimit
		}
		n := min(int64(chunk), size-off)
		base := max(int64(0), min(n, s.db.stat.Size-off))
		if base > 0 {
			if _, err := s.db.f.ReadAt(a[:base], off); err != nil {
				return imageUnreadable
			}
		}
		if _, err := f.ReadAt(b[:n], off); err != nil {
			return imageUnreadable
		}
		for i := int64(0); i < n; i += page {
			pg := uint32((off+i)/page + 1)
			switch pos, ok := overlay[pg]; {
			case pg == lock:
				clear(a[i : i+page])
				clear(b[i : i+page])
			case ok:
				if _, err := s.wal.f.ReadAt(a[i:i+page], pos); err != nil {
					return imageUnreadable
				}
			case i >= base:
				return imageInvalid
			}
		}
		if !bytes.Equal(a[:n], b[:n]) {
			return imageDiffers
		}
	}
	return imageMatches
}
