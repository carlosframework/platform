//go:build linux

package instancefs

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// These are the directory operations the layout pass performs on the raw
// directories behind the instance bind mounts (isolated-exec design §3.2).
// A flat tenant shares the agent's uid during the transition and can plant
// a symlink anywhere the agent can write, so every one of them works from a
// directory fd that openDir opened without following any symlink, and names
// exactly one entry beneath it. The *at calls do not follow a symlink at
// that last component either: mkdirat answers EEXIST, renameat and unlinkat
// act on the link itself, and fstatat is told not to.

// EnsureDirBeneath makes sure name, directly under dir, is a real
// directory and reports what is there. It creates it with mkdirat when it
// is absent, so its group and setgid come from dir the way the kernel
// hands them out, and leaves an existing directory exactly as it is. It
// never changes a mode or an owner: a chmod by a caller outside the
// directory's group silently clears setgid, and a chown into a group the
// caller is not in fails, so the caller checks the returned stat and
// refuses what it cannot vouch for. Anything else at name, a symlink or a
// file, is refused and left untouched.
func EnsureDirBeneath(dir, name string, perm os.FileMode) (DirStat, error) {
	if err := bareName(name); err != nil {
		return DirStat{}, err
	}
	dfd, err := openDir(dir)
	if err != nil {
		return DirStat{}, err
	}
	defer unix.Close(dfd)
	path := filepath.Join(dir, name)
	if err := unix.Mkdirat(dfd, name, uint32(perm.Perm())); err != nil && !errors.Is(err, unix.EEXIST) {
		return DirStat{}, &os.PathError{Op: "mkdirat", Path: path, Err: err}
	}
	var st unix.Stat_t
	if err := unix.Fstatat(dfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return DirStat{}, &os.PathError{Op: "fstatat", Path: path, Err: err}
	}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		return dirStatOf(&st), nil
	case unix.S_IFLNK:
		return DirStat{}, fmt.Errorf("%w: %s", ErrSymlink, path)
	}
	return DirStat{}, fmt.Errorf("instancefs: %s is not a directory", path)
}

// StatDir reports dir itself, opened without following a symlink at any
// component.
func StatDir(dir string) (DirStat, error) {
	fd, err := openDir(dir)
	if err != nil {
		return DirStat{}, err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return DirStat{}, &os.PathError{Op: "fstat", Path: dir, Err: err}
	}
	return dirStatOf(&st), nil
}

func dirStatOf(st *unix.Stat_t) DirStat {
	mode := os.ModeDir | os.FileMode(st.Mode&0o777)
	if st.Mode&unix.S_ISUID != 0 {
		mode |= os.ModeSetuid
	}
	if st.Mode&unix.S_ISGID != 0 {
		mode |= os.ModeSetgid
	}
	if st.Mode&unix.S_ISVTX != 0 {
		mode |= os.ModeSticky
	}
	return DirStat{Mode: mode, UID: int(st.Uid), GID: int(st.Gid)}
}

// RenameBetween renames srcName in srcDir to dstName in dstDir. Both
// directories are opened without following a symlink at any component, so
// neither side of the rename can be redirected; the entry itself moves as
// whatever it is, a link included. An existing entry at the destination is
// replaced, as rename(2) always does: callers that must not replace
// something check for it first.
func RenameBetween(srcDir, srcName, dstDir, dstName string) error {
	if err := bareName(srcName); err != nil {
		return err
	}
	if err := bareName(dstName); err != nil {
		return err
	}
	sfd, err := openDir(srcDir)
	if err != nil {
		return err
	}
	defer unix.Close(sfd)
	dfd, err := openDir(dstDir)
	if err != nil {
		return err
	}
	defer unix.Close(dfd)
	if err := unix.Renameat(sfd, srcName, dfd, dstName); err != nil {
		return &os.LinkError{Op: "renameat", Old: filepath.Join(srcDir, srcName), New: filepath.Join(dstDir, dstName), Err: err}
	}
	return nil
}

// RemoveBeneath unlinks name, a non-directory entry directly under dir. A
// symlink there is removed, never its target.
func RemoveBeneath(dir, name string) error {
	if err := bareName(name); err != nil {
		return err
	}
	dfd, err := openDir(dir)
	if err != nil {
		return err
	}
	defer unix.Close(dfd)
	if err := unix.Unlinkat(dfd, name, 0); err != nil {
		return &os.PathError{Op: "unlinkat", Path: filepath.Join(dir, name), Err: err}
	}
	return nil
}

// RenameBetweenNoReplace is RenameBetween that refuses to replace anything
// at the destination (RENAME_NOREPLACE): EEXIST comes back instead. It is
// for a caller that must not lose what is already at a name, however the
// name came to be taken.
func RenameBetweenNoReplace(srcDir, srcName, dstDir, dstName string) error {
	if err := bareName(srcName); err != nil {
		return err
	}
	if err := bareName(dstName); err != nil {
		return err
	}
	sfd, err := openDir(srcDir)
	if err != nil {
		return err
	}
	defer unix.Close(sfd)
	dfd, err := openDir(dstDir)
	if err != nil {
		return err
	}
	defer unix.Close(dfd)
	if err := unix.Renameat2(sfd, srcName, dfd, dstName, unix.RENAME_NOREPLACE); err != nil {
		return &os.LinkError{Op: "renameat2", Old: filepath.Join(srcDir, srcName), New: filepath.Join(dstDir, dstName), Err: err}
	}
	return nil
}

// RenameAtNoReplace is RenameBetweenNoReplace between two directories the
// caller already holds open (OpenDirBeneath): nothing is resolved by path,
// so the entry moves between exactly those directories, and a caller can
// sync the same descriptors afterwards. EEXIST comes back when dstName is
// taken.
func RenameAtNoReplace(srcDir *os.File, srcName string, dstDir *os.File, dstName string) error {
	if err := bareName(srcName); err != nil {
		return err
	}
	if err := bareName(dstName); err != nil {
		return err
	}
	if err := unix.Renameat2(int(srcDir.Fd()), srcName, int(dstDir.Fd()), dstName, unix.RENAME_NOREPLACE); err != nil {
		return &os.LinkError{Op: "renameat2", Old: filepath.Join(srcDir.Name(), srcName), New: filepath.Join(dstDir.Name(), dstName), Err: err}
	}
	return nil
}

// RemoveAllBeneath removes name, directly under dir, and everything below
// it. No symlink is followed at any depth: dir itself is opened without
// following one (ErrSymlink), every entry is examined with fstatat
// AT_SYMLINK_NOFOLLOW, and a symlink is unlinked, never its target. A
// tenant sharing the agent's uid can plant links and directories in a run
// directory (run spec §5.2); this is the only way the agent deletes one.
// A missing name is not an error.
//
// Neither depth nor width costs descriptors or much memory (F6). The walk
// holds at most three directory descriptors, dir's included, keeps a stack
// of names rather than descriptors, and reads entries 256 at a time. At
// 65,536 levels it moves the directory it would descend into up into name
// itself and carries on, so any depth is removed with that stack. An
// interrupted removal leaves a smaller tree that the next call finishes.
func RemoveAllBeneath(dir, name string) error {
	if err := bareName(name); err != nil {
		return err
	}
	r := newTreeRemover(treeRemover{dir: dir, top: name, path: filepath.Join(dir, name)})
	return r.remove()
}

// removeAllAt is RemoveAllBeneath for a directory the caller already holds
// open as parent (path names it, for errors). The walk never reopens
// parent by path: when it backs up above its anchor it duplicates parent,
// so every removal stays in the storage the caller opened (PurgeProven).
func removeAllAt(parent int, name, path string) error {
	if err := bareName(name); err != nil {
		return err
	}
	r := newTreeRemover(treeRemover{dir: filepath.Dir(path), top: name, path: path, held: parent, holdsDir: true})
	return r.remove()
}

// configureRemover, when set, adjusts every walk RemoveAllBeneath and
// removeAllAt start (a smaller depth bound, hooks). Tests only.
var configureRemover func(*treeRemover)

func newTreeRemover(r treeRemover) *treeRemover {
	r.maxDepth = removeMaxDepth
	if configureRemover != nil {
		configureRemover(&r)
	}
	return &r
}

const (
	removeBatch    = 256
	removeMaxDepth = 65536
	// removeVanishedRetries is how many times in a row the walk looks again
	// for a directory that went between its listing and the descent.
	removeVanishedRetries = 64
	// removeAnchorEvery is how far apart the walk's one kept directory
	// descriptor (its anchor) sits in a deep tree, so that backing up a
	// level re-walks at most this many components rather than the whole
	// depth.
	removeAnchorEvery = 256
	// removeHoistTries is how many fresh random names a hoist tries before
	// it gives up. Each is 128 bits from crypto/rand, so a second try means
	// a freak collision, not a name anyone planted.
	removeHoistTries = 4
)

// treeRemover is one RemoveAllBeneath walk.
//
// The directory it works in is named by depth: -1 is dir, 0 is top, and n
// is the n names of stack below top. It reaches one by walking down from
// its anchor, one component at a time from the parent's descriptor,
// closing each parent once the child is open. Nothing joined from the
// tree's names ever reaches the kernel, so the depth of the tree and the
// length of its paths do not matter. The anchor is dir's descriptor or a
// directory on the current stack at a multiple of removeAnchorEvery; to
// back up above it the walk reopens dir as RemoveAllBeneath first did and
// checks that top is still the directory it started on. At most three
// descriptors are open at once: the anchor, the one being walked from and
// the one being opened.
type treeRemover struct {
	dir, top, path string
	maxDepth       int
	// held is a descriptor for dir the caller keeps open, used only when
	// holdsDir is set: the walk then duplicates it instead of opening dir
	// by path.
	held     int
	holdsDir bool
	// afterBatch runs after each batch of entries is handled, with the
	// stack of names below top. Tests only; nil in production.
	afterBatch func(stack []string) error
	// beforeOpen runs just before the walk descends into child, and
	// beforeHoist just before it hoists child. Tests only; nil in
	// production.
	beforeOpen  func(stack []string, child string)
	beforeHoist func(stack []string, child string)
	// hoistName names a hoisted directory; nil means a random name.
	// Tests only.
	hoistName func() string

	stack       []string
	anchor      int // a descriptor, or -1 for none
	anchorDepth int
	topDev      uint64
	topIno      uint64
	live, peak  int // directory descriptors open now, and at most
	hoisted     int // directories moved up into top so far
	buf         []byte
	off, end    int
	names       []string
}

func (r *treeRemover) remove() (err error) {
	r.anchor = -1
	defer r.dropAnchor()
	if err = r.anchorAtDir(); err != nil {
		return err
	}
	var st unix.Stat_t
	if err := unix.Fstatat(r.anchor, r.top, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return &os.PathError{Op: "fstatat", Path: r.path, Err: err}
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		if err := unix.Unlinkat(r.anchor, r.top, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return &os.PathError{Op: "unlinkat", Path: r.path, Err: err}
		}
		return nil
	}
	r.topDev, r.topIno = uint64(st.Dev), uint64(st.Ino)
	cur, err := r.at(0)
	if errors.Is(err, unix.ENOENT) {
		// top went between the stat and the open: nothing of it has been
		// touched, so this is still "not there".
		return nil
	}
	if err != nil {
		return r.walkError(err)
	}
	// From here on removal has begun, and every error goes through
	// changed: none of them may read as "already absent".
	return r.changed(r.walk(cur))
}

// walk removes the tree from cur, top's descriptor, down. Its errors are
// mid-walk errors; remove passes them through changed.
func (r *treeRemover) walk(cur int) error {
	vanished := 0
	for {
		child, err := r.clear(cur)
		if err != nil {
			r.release(cur)
			return err
		}
		if child != "" {
			if len(r.stack) >= r.maxDepth {
				if r.beforeHoist != nil {
					r.beforeHoist(r.stack, child)
				}
				err := r.hoist(cur, child)
				if errors.Is(err, errHoistGone) && vanished < removeVanishedRetries {
					vanished++ // as for a descent: list cur again
					continue
				}
				if err != nil {
					r.release(cur)
					return err
				}
				vanished = 0
				continue
			}
			if r.beforeOpen != nil {
				r.beforeOpen(r.stack, child)
			}
			next, err := r.open(cur, child)
			if errors.Is(err, unix.ENOENT) && vanished < removeVanishedRetries {
				// It went after the listing: list cur again. It is not
				// the end of the tree.
				vanished++
				continue
			}
			r.release(cur)
			if err != nil {
				return &os.PathError{Op: "openat2", Path: r.where(child), Err: err}
			}
			vanished = 0
			r.stack = append(r.stack, child)
			cur = next
			if d := len(r.stack); d%removeAnchorEvery == 0 {
				r.setAnchor(cur, d)
			}
			continue
		}
		// cur is empty: back up a level and remove it from its parent.
		depth := len(r.stack)
		if cur == r.anchor {
			r.dropAnchor()
		} else {
			r.release(cur)
		}
		name := r.top
		if depth > 0 {
			name = r.stack[depth-1]
		}
		parent, err := r.at(depth - 1)
		if err != nil {
			return r.walkError(err)
		}
		if err := unix.Unlinkat(parent, name, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOENT) {
			r.release(parent)
			return &os.PathError{Op: "unlinkat", Path: r.where(name), Err: err}
		}
		if depth == 0 {
			r.release(parent)
			return nil
		}
		r.stack = r.stack[:depth-1]
		cur = parent
	}
}

// where names an entry for errors only; it is never opened.
func (r *treeRemover) where(name string) string {
	if len(r.stack) == 0 {
		return filepath.Join(r.path, name)
	}
	return fmt.Sprintf("%s/<%d levels>/%s", r.path, len(r.stack), name)
}

func (r *treeRemover) walkError(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) || errors.Is(err, ErrSymlink) {
		return err
	}
	return &os.PathError{Op: "openat2", Path: r.where("."), Err: err}
}

// changed is the one policy for errors once removal has begun: remove
// passes everything walk returns through it. A directory the walk already
// stood in (or dir, or top) that is now missing was moved, perhaps out of
// the tree with what it holds, so "no such file" here is never evidence
// that the tree is gone: callers map that to success. It keeps the text
// but drops ENOENT from the chain. Other errors pass unchanged.
func (r *treeRemover) changed(err error) error {
	if errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("instancefs: %s changed during removal: %v", r.path, err)
	}
	return err
}

// errHoistGone is hoist's answer when child went before it could be moved.
var errHoistGone = errors.New("instancefs: hoisted directory went first")

// hoist moves child, a directory in cur at the depth bound, up into top
// under a fresh name, so the walk meets it again near the top instead of
// keeping more names. Both directories are inside the tree being removed;
// top is reopened from dir as at does, checked to be the directory the walk
// began on, and renameat2 follows no link and replaces nothing. The name is
// 128 random bits, so nothing already in top (a tenant's planted names, an
// interrupted walk's leftovers) can make the move fail every time: each
// hoist strictly shortens the deepest path and a retry always finds a name.
// cur stays open. The anchor is dropped unless it is cur, so at most three
// descriptors are open: cur, dir and top.
func (r *treeRemover) hoist(cur int, child string) error {
	if r.anchor != cur {
		r.dropAnchor()
	}
	d, err := r.openDirFD()
	if err != nil {
		return err
	}
	top, err := r.open(d, r.top)
	r.closeDirFD(d)
	if err == nil {
		if err = r.sameTop(top); err != nil {
			r.release(top)
		}
	}
	if err != nil {
		return r.walkError(err)
	}
	defer r.release(top)
	for range removeHoistTries {
		name := ".carlos-removing-" + rand.Text()
		if r.hoistName != nil {
			name = r.hoistName()
		}
		err = unix.Renameat2(cur, child, top, name, unix.RENAME_NOREPLACE)
		if err == nil {
			r.hoisted++
			return nil
		}
		if errors.Is(err, unix.ENOENT) {
			return errHoistGone
		}
		if !errors.Is(err, unix.EEXIST) {
			break
		}
	}
	return &os.PathError{Op: "renameat2", Path: r.where(child), Err: err}
}

// open opens the directory name under parent: exactly one component, never
// through a symlink and never out of parent.
func (r *treeRemover) open(parent int, name string) (int, error) {
	how := unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
	}
	var fd int
	var err error
	for range 8 {
		if fd, err = unix.Openat2(parent, name, &how); err != unix.EINTR && err != unix.EAGAIN {
			break
		}
	}
	if err != nil {
		return -1, err
	}
	r.live++
	r.peak = max(r.peak, r.live)
	return fd, nil
}

// release closes fd unless it is the anchor.
func (r *treeRemover) release(fd int) {
	if fd >= 0 && fd != r.anchor {
		unix.Close(fd)
		r.live--
	}
}

func (r *treeRemover) dropAnchor() {
	if r.anchor >= 0 {
		unix.Close(r.anchor)
		r.live--
		r.anchor = -1
	}
}

func (r *treeRemover) setAnchor(fd, depth int) {
	r.dropAnchor()
	r.anchor, r.anchorDepth = fd, depth
}

// openDirFD opens dir exactly as RemoveAllBeneath's caller named it, or
// duplicates the caller's held descriptor for it. closeDirFD gives it back.
func (r *treeRemover) openDirFD() (int, error) {
	var fd int
	var err error
	if r.holdsDir {
		if fd, err = unix.FcntlInt(uintptr(r.held), unix.F_DUPFD_CLOEXEC, 0); err != nil {
			return -1, &os.PathError{Op: "dup", Path: r.dir, Err: err}
		}
	} else if fd, err = openDir(r.dir); err != nil {
		return -1, err
	}
	r.live++
	r.peak = max(r.peak, r.live)
	return fd, nil
}

func (r *treeRemover) closeDirFD(fd int) {
	unix.Close(fd)
	r.live--
}

// anchorAtDir makes dir the walk's anchor.
func (r *treeRemover) anchorAtDir() error {
	r.dropAnchor()
	fd, err := r.openDirFD()
	if err != nil {
		return err
	}
	r.anchor, r.anchorDepth = fd, -1
	return nil
}

// at returns a descriptor for the directory at depth d, which may be the
// anchor itself; the caller gives it back with release.
func (r *treeRemover) at(d int) (int, error) {
	if r.anchor >= 0 && r.anchorDepth > d {
		r.dropAnchor()
	}
	if r.anchor < 0 {
		if err := r.anchorAtDir(); err != nil {
			return -1, err
		}
	}
	keep := d / removeAnchorEvery * removeAnchorEvery
	fd, depth := r.anchor, r.anchorDepth
	for depth < d {
		name := r.top
		if depth >= 0 {
			name = r.stack[depth]
		}
		next, err := r.open(fd, name)
		if err == nil && depth == -1 {
			err = r.sameTop(next)
		}
		r.release(fd)
		if err != nil {
			if next >= 0 {
				r.release(next)
			}
			return -1, err
		}
		fd, depth = next, depth+1
		if depth > 0 && depth == keep && depth > r.anchorDepth {
			r.setAnchor(fd, depth)
		}
	}
	return fd, nil
}

// sameTop refuses a top that is no longer the directory the walk began on.
func (r *treeRemover) sameTop(fd int) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if uint64(st.Dev) != r.topDev || uint64(st.Ino) != r.topIno {
		return fmt.Errorf("instancefs: %s was replaced during removal", r.path)
	}
	return nil
}

// clear removes what it can of the directory fd, reading it from the start
// in batches: every non-directory, and every directory that is already
// empty. It returns the first directory that is not, to descend into, or
// "" once fd is empty.
func (r *treeRemover) clear(fd int) (string, error) {
	if _, err := unix.Seek(fd, 0, io.SeekStart); err != nil {
		return "", &os.PathError{Op: "seek", Path: r.where("."), Err: err}
	}
	r.off, r.end = 0, 0
	for {
		names, err := r.batch(fd)
		if err != nil {
			return "", &os.PathError{Op: "getdents", Path: r.where("."), Err: err}
		}
		if len(names) == 0 {
			return "", nil
		}
		for _, name := range names {
			var st unix.Stat_t
			if err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				if errors.Is(err, unix.ENOENT) {
					continue
				}
				return "", &os.PathError{Op: "fstatat", Path: r.where(name), Err: err}
			}
			flags := 0
			if st.Mode&unix.S_IFMT == unix.S_IFDIR {
				flags = unix.AT_REMOVEDIR
			}
			err := unix.Unlinkat(fd, name, flags)
			if flags != 0 && (errors.Is(err, unix.ENOTEMPTY) || errors.Is(err, unix.EEXIST)) {
				return name, nil
			}
			if err != nil && !errors.Is(err, unix.ENOENT) {
				return "", &os.PathError{Op: "unlinkat", Path: r.where(name), Err: err}
			}
		}
		if r.afterBatch != nil {
			if err := r.afterBatch(r.stack); err != nil {
				return "", err
			}
		}
	}
}

// batch returns up to removeBatch more names from fd, none at its end.
func (r *treeRemover) batch(fd int) ([]string, error) {
	if r.buf == nil {
		r.buf = make([]byte, 8192)
	}
	r.names = r.names[:0]
	for len(r.names) < removeBatch {
		if r.off >= r.end {
			n, err := unix.Getdents(fd, r.buf)
			for err == unix.EINTR {
				n, err = unix.Getdents(fd, r.buf)
			}
			if err != nil {
				return nil, err
			}
			if n <= 0 {
				break
			}
			r.off, r.end = 0, n
		}
		var consumed int
		consumed, _, r.names = unix.ParseDirent(r.buf[r.off:r.end], removeBatch-len(r.names), r.names)
		r.off += consumed
	}
	return r.names, nil
}
