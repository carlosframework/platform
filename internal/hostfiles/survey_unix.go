//go:build unix

package hostfiles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// SurveyAt walks the tree beneath dir, a directory the caller opened and
// keeps, and says what publishing it and restoring it elsewhere would lose.
// It walks as SyncDirAt does (no link followed, nothing waited on), reads no
// file's contents and writes nothing. skip is SyncDirAt's: an entry it
// excludes is neither counted nor lost. An entry that goes while it walks is
// ignored, so the answer is about the tree as each part was met.
// TestSurveyAgreesWithRestore holds it to what a publish and a restore do.
func SurveyAt(ctx context.Context, dir *os.File, skip func(rel string, isDir bool) bool) (Survey, error) {
	root, err := handleOf(dir)
	if err != nil {
		return Survey{}, err
	}
	if _, err := root.f.Seek(0, io.SeekStart); err != nil {
		return Survey{}, err
	}
	var s Survey
	if _, err := s.walk(ctx, root, "", skip); err != nil {
		return Survey{}, err
	}
	return s, nil
}

// errListing is a directory whose listing failed part way: its entries
// can't be read, which is a loss of the directory's.
var errListing = errors.New("hostfiles: listing failed")

// walk surveys d's entries, whose paths begin with prefix, and says whether
// there were any. Its error is ctx's end, or errListing.
func (s *Survey) walk(ctx context.Context, d *dirHandle, prefix string, skip func(string, bool) bool) (some bool, err error) {
	var stop error
	err = EachName(ctx, d.f, func(name string) error {
		some = true
		stop = s.entry(ctx, d, name, prefix+name, skip)
		return stop
	})
	if err == nil || stop != nil || ctx.Err() != nil {
		return some, err
	}
	return some, fmt.Errorf("%w: %w", errListing, err)
}

// entry surveys d's entry name. Its only error is ctx's end.
func (s *Survey) entry(ctx context.Context, d *dirHandle, name, rel string, skip func(string, bool) bool) error {
	st, err := d.look(name)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	// Each entry is judged once, on its own path: skip is asked of every
	// directory on the way down, so nothing beneath one it excludes is met.
	if err == nil && skip != nil && skip(rel, isDir(st)) {
		return nil
	}
	if why := unstorable(rel); why != "" {
		s.Lose(why, rel)
		return nil
	}
	switch {
	case err != nil:
		s.Lose(LossUnreadable, rel)
	case isDir(st):
		return s.folder(ctx, d, name, rel, skip)
	case st.Mode&unix.S_IFMT == unix.S_IFLNK:
		s.Lose(LossLink, rel)
	case !isRegular(st):
		s.Lose(LossSpecial, rel)
	case st.Nlink > 1: // a restore makes a file of each name
		s.Lose(LossLink, rel)
	case st.Size > MaxFileBytes:
		s.Lose(LossTooLarge, rel)
	default:
		s.file(d, name, rel, st.Size)
	}
	return nil
}

// folder surveys the directory name inside d. An empty one is a loss: a
// manifest names files alone, so a restore never makes it.
func (s *Survey) folder(ctx context.Context, d *dirHandle, name, rel string, skip func(string, bool) bool) error {
	betweenLookAndOpen()
	sub, err := d.openDir(name)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		s.Lose(LossUnreadable, rel)
		return nil
	}
	defer sub.Close()
	some, err := s.walk(ctx, sub, rel+"/", skip)
	switch {
	case errors.Is(err, errListing):
		s.Lose(LossUnreadable, rel)
	case err != nil:
		return err
	case !some:
		s.Lose(LossEmptyFolder, rel)
	}
	return nil
}

// file counts a regular file a publish could open, with readStable's own
// open, closed again unread.
func (s *Survey) file(d *dirHandle, name, rel string, size int64) {
	betweenLookAndOpen()
	fd, err := unix.Openat(int(d.f.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if errors.Is(err, unix.ENOENT) {
		return
	}
	if err != nil {
		s.Lose(LossUnreadable, rel)
		return
	}
	unix.Close(fd)
	s.Files++
	s.Bytes += size
}
