//go:build linux

package mediahandler

import (
	"io/fs"
	"os"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/media"
)

// collectBetween, when set, runs between an output's Lstat and its
// open, and with "." between the output directory's Lstat and its
// open. Tests use it to swap the file in that window; nil in
// production.
var collectBetween func(name string)

// collect opens the outputs names, in order, inside dir, through one
// directory descriptor it holds (os.OpenRoot; dir must be a directory,
// not a link: openOutputDir), for upload (spec §6 "Collecting
// outputs"). It runs only once ffmpeg and every descendant
// are dead (childrenDead), so nothing changes the directory under it;
// the checks below hold even if something could. For each name:
//
//   - Lstat inside the root: a symlink, or anything but a regular file,
//     is refused without being opened (a FIFO would block an open, a
//     device would read anything);
//   - open inside the root with O_RDONLY|O_NOFOLLOW|O_NONBLOCK: a FIFO
//     swapped in after the Lstat cannot block the handler. os.Root
//     follows a final symlink that stays inside the root even with
//     O_NOFOLLOW, so the inode check below, not the flag, is what
//     refuses a link swapped in;
//   - Fstat of the open file: a regular file, exactly one link (a hard
//     link could name a file outside the output directory, or one the
//     upload would race), the same device and inode as the Lstat (the
//     open is of the file checked), and a size of 1 to bounds[name].
//
// Every refusal is an outputRefused: engine_failed, but for video.mp4
// or audio.mp4 over its bound, which is output_too_large. On a refusal
// every file collect opened is closed and no later name is opened. The
// files answered stay open until the caller closes them
// (closeCollected); each upload reads from its file, never the path
// again.
func collect(dir string, names []string, bounds map[string]int64) (out []collected, err error) {
	root, err := openOutputDir(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	defer func() {
		if err != nil {
			closeCollected(out)
			out = nil
		}
	}()
	for _, name := range names {
		c, err := collectOne(root, name, bounds[name])
		if err != nil {
			return out, err
		}
		out = append(out, c)
	}
	return out, nil
}

// openOutputDir opens dir as collect's root. dir itself must be a
// directory, not a symlink to one (the child runs as the user that owns
// the scratch, so it could have put a link where the directory was),
// and the root opened must be the directory checked.
func openOutputDir(dir string) (*os.Root, error) {
	refuse := func(why string) (*os.Root, error) {
		return nil, outputRefused{"the output directory", why, media.CodeEngineFailed}
	}
	lfi, err := os.Lstat(dir)
	if err != nil {
		return refuse("cannot be read: " + sysReason(err))
	}
	if !lfi.IsDir() {
		return refuse("not a directory")
	}
	if collectBetween != nil {
		collectBetween(".")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return refuse("cannot be opened: " + sysReason(err))
	}
	rfi, err := root.Stat(".")
	if err != nil || !os.SameFile(lfi, rfi) {
		root.Close()
		return refuse("not the directory checked before the open")
	}
	return root, nil
}

// collectOne opens and checks one output; see collect.
func collectOne(root *os.Root, name string, bound int64) (collected, error) {
	refuse := func(why string) (collected, error) {
		return collected{}, outputRefused{name, why, media.CodeEngineFailed}
	}
	if !plainName(name) || bound <= 0 {
		return refuse("not an output name")
	}
	lfi, err := root.Lstat(name)
	if err != nil {
		return refuse("cannot be read: " + sysReason(err))
	}
	switch {
	case lfi.Mode()&fs.ModeSymlink != 0:
		return refuse("a symlink")
	case !lfi.Mode().IsRegular():
		return refuse("not a regular file")
	}
	lst, ok := lfi.Sys().(*syscall.Stat_t)
	if !ok {
		return refuse("no file status")
	}
	if collectBetween != nil {
		collectBetween(name)
	}
	f, err := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return refuse("cannot be opened: " + sysReason(err))
	}
	c, err := checkOpened(f, name, bound, lst)
	if err != nil {
		f.Close()
		return collected{}, err
	}
	return c, nil
}

// checkOpened holds the open file f to the Lstat's lst; see collect.
func checkOpened(f *os.File, name string, bound int64, lst *syscall.Stat_t) (collected, error) {
	refuse := func(why string) (collected, error) {
		return collected{}, outputRefused{name, why, media.CodeEngineFailed}
	}
	fi, err := f.Stat()
	if err != nil {
		return refuse("cannot be read: " + sysReason(err))
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	switch {
	case !ok:
		return refuse("no file status")
	case !fi.Mode().IsRegular():
		return refuse("not a regular file when opened")
	case st.Dev != lst.Dev || st.Ino != lst.Ino:
		return refuse("not the file checked before the open")
	case st.Nlink != 1:
		return refuse("has " + strconv.FormatUint(uint64(st.Nlink), 10) + " links")
	case fi.Size() < 1:
		return refuse("empty")
	case fi.Size() > bound:
		code := media.CodeEngineFailed
		if mediaOutput(name) {
			code = media.CodeOutputTooLarge
		}
		return collected{}, outputRefused{name, "over its " + strconv.FormatInt(bound, 10) + "-byte bound", code}
	}
	return collected{Name: name, File: f, Size: fi.Size()}, nil
}

// scratchFull reports whether the file system holding dir is full by
// diskIsFull's rule. A statfs that fails is not full: the failure
// keeps the code it had.
func scratchFull(dir string) bool {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return false
	}
	return diskIsFull(st.Bavail, uint64(st.Bsize), st.Files, st.Ffree)
}
