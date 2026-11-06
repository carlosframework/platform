//go:build linux

package democlaim

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/instancefs"
	"golang.org/x/sys/unix"
)

// Source holds the stopped demo's DB and optional WAL by descriptor. No
// SQLite connection is opened here. The caller must prove stop before entry.
type Source struct {
	DB, WAL           *os.File
	DBBytes, WALBytes int64
	dir               *os.File
	base              string
	dbStat, walStat   unix.Stat_t
}

func OpenSource(dir, base string) (s *Source, err error) {
	if !filepath.IsAbs(dir) || base == "" || base == "." || base == ".." || strings.ContainsAny(base, "/\\\x00") {
		return nil, ErrSnapshot
	}
	d, err := instancefs.OpenDirBeneath(dir, ".")
	if err != nil {
		return nil, err
	}
	s = &Source{dir: d, base: base}
	defer func() {
		if err != nil {
			s.Close()
			s = nil
		}
	}()
	s.DB, s.dbStat, err = s.open(base)
	if err != nil {
		return s, err
	}
	s.DBBytes = s.dbStat.Size
	if s.DBBytes <= 0 || s.DBBytes > MaxSnapshotBytes {
		return s, ErrSnapshot
	}
	s.WAL, s.walStat, err = s.open(base + "-wal")
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return s, err
	}
	if s.WAL != nil {
		s.WALBytes = s.walStat.Size
	}
	if s.WALBytes > MaxSnapshotBytes-s.DBBytes {
		return s, ErrSnapshot
	}
	return s, nil
}

func (s *Source) open(name string) (*os.File, unix.Stat_t, error) {
	var st unix.Stat_t
	fd, err := unix.Openat2(int(s.dir.Fd()), name, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NONBLOCK, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS})
	if err != nil {
		return nil, st, err
	}
	if err = unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return nil, st, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Size < 0 {
		unix.Close(fd)
		return nil, st, ErrSnapshot
	}
	return os.NewFile(uintptr(fd), name), st, nil
}

func (s *Source) VerifyUnchanged() error {
	for _, entry := range []struct {
		name string
		file *os.File
		stat unix.Stat_t
	}{{s.base, s.DB, s.dbStat}, {s.base + "-wal", s.WAL, s.walStat}} {
		f, st, err := s.open(entry.name)
		if entry.file == nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if f != nil {
				f.Close()
			}
			return ErrSnapshot
		}
		if err != nil {
			return err
		}
		f.Close()
		var held unix.Stat_t
		if err = unix.Fstat(int(entry.file.Fd()), &held); err != nil {
			return err
		}
		unchanged := func(a, b unix.Stat_t) bool {
			return a.Dev == b.Dev && a.Ino == b.Ino && a.Size == b.Size && a.Mtim == b.Mtim && a.Ctim == b.Ctim && b.Nlink == 1 && b.Mode&unix.S_IFMT == unix.S_IFREG
		}
		if !unchanged(entry.stat, st) || !unchanged(entry.stat, held) {
			return ErrSnapshot
		}
	}
	return nil
}

func (s *Source) Close() error {
	var errs []error
	for _, f := range []*os.File{s.DB, s.WAL, s.dir} {
		if f != nil {
			errs = append(errs, f.Close())
		}
	}
	s.DB, s.WAL, s.dir = nil, nil, nil
	return errors.Join(errs...)
}
