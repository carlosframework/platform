//go:build linux

package hostbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

var ErrTypedParkUnsupported = errors.New("hostbox: typed park unsupported")

// TypedParker resolves inventory root IDs only from trusted configuration.
// ParkedRoot is the provisioned filesystem root containing .parked.
type TypedParker struct {
	Roots                                     map[string]string
	ParkedRoots                               map[string]string
	ParkedRoot, Incarnation, Host, Retirement string
	syncParents                               func(int, int) error
}

func (p TypedParker) validate() error {
	if (p.ParkedRoot == "" && len(p.ParkedRoots) == 0) || !component(p.Incarnation) || !component(p.Host) || !component(p.Retirement) || len(p.Roots) == 0 {
		return ErrTypedInventory
	}
	return nil
}

// CaptureArtifact records the no-follow inode identity used at retirement.
func (p TypedParker) CaptureArtifact(rootID, name, owner string, kind ArtifactKind) (Artifact, error) {
	if err := p.validate(); err != nil {
		return Artifact{}, err
	}
	rootPath, ok := p.Roots[rootID]
	if !ok || !managedName(name) || owner == "" {
		return Artifact{}, ErrTypedInventory
	}
	fd, err := openParent(rootPath, name, false)
	if err != nil {
		return Artifact{}, err
	}
	defer unix.Close(fd.dir)
	var st unix.Stat_t
	if err := unix.Fstatat(fd.dir, fd.base, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return Artifact{}, err
	}
	return Artifact{Kind: kind, Root: rootID, Name: name, Owner: owner, Dev: uint64(st.Dev), Ino: st.Ino, Type: st.Mode & unix.S_IFMT}, nil
}

func (p TypedParker) Park(ctx context.Context, id string, a Artifact) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := p.validate(); err != nil {
		return err
	}
	if id == "" || !managedName(a.Name) || a.Dev == 0 || a.Ino == 0 || a.Type == 0 {
		return ErrTypedInventory
	}
	srcRoot, ok := p.Roots[a.Root]
	if !ok {
		return ErrTypedInventory
	}
	src, err := openParent(srcRoot, a.Name, false)
	if err != nil {
		return err
	}
	defer unix.Close(src.dir)
	var st unix.Stat_t
	if err := unix.Fstatat(src.dir, src.base, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return p.verifyDestination(a, src.dir)
		}
		return err
	}
	if !sameArtifact(a, &st) {
		return ErrChanged
	}
	dstRel := filepath.Join(".parked", p.Incarnation, p.Host, p.Retirement, a.Root, a.Name)
	parkedRoot := p.ParkedRoots[a.Root]
	if parkedRoot == "" {
		parkedRoot = p.ParkedRoot
	}
	if parkedRoot == "" {
		return ErrTypedInventory
	}
	dst, err := openParent(parkedRoot, dstRel, true)
	if err != nil {
		return err
	}
	defer unix.Close(dst.dir)
	var srcFS, dstFS unix.Stat_t
	if err := unix.Fstat(src.dir, &srcFS); err != nil {
		return err
	}
	if err := unix.Fstat(dst.dir, &dstFS); err != nil {
		return err
	}
	if srcFS.Dev != dstFS.Dev {
		return unix.EXDEV
	}
	if err := unix.Renameat2(src.dir, src.base, dst.dir, dst.base, unix.RENAME_NOREPLACE); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return ErrChanged
		}
		return err
	}
	return p.sync(src.dir, dst.dir)
}

func (p TypedParker) verifyDestination(a Artifact, srcParent int) error {
	rel := filepath.Join(".parked", p.Incarnation, p.Host, p.Retirement, a.Root, a.Name)
	parkedRoot := p.ParkedRoots[a.Root]
	if parkedRoot == "" {
		parkedRoot = p.ParkedRoot
	}
	if parkedRoot == "" {
		return ErrTypedInventory
	}
	fd, err := openParent(parkedRoot, rel, false)
	if err != nil {
		return err
	}
	defer unix.Close(fd.dir)
	var st unix.Stat_t
	if err := unix.Fstatat(fd.dir, fd.base, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if !sameArtifact(a, &st) {
		return ErrChanged
	}
	return p.sync(srcParent, fd.dir)
}

func (p TypedParker) sync(a, b int) error {
	if p.syncParents != nil {
		return p.syncParents(a, b)
	}
	return syncFDs(a, b)
}

type parentFD struct {
	dir  int
	base string
}

func openParent(rootPath, name string, create bool) (parentFD, error) {
	root, err := unix.Open(rootPath, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return parentFD{}, err
	}
	parts := strings.Split(filepath.Clean(name), string(filepath.Separator))
	cur := root
	for _, part := range parts[:len(parts)-1] {
		next, er := unix.Openat(cur, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		if er != nil && create && errors.Is(er, unix.ENOENT) {
			if er = unix.Mkdirat(cur, part, 0o700); er == nil || errors.Is(er, unix.EEXIST) {
				if er == nil {
					er = unix.Fsync(cur)
				}
				if er != nil {
					if cur != root {
						unix.Close(cur)
					}
					unix.Close(root)
					return parentFD{}, er
				}
				next, er = unix.Openat(cur, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
			}
		}
		if cur != root {
			unix.Close(cur)
		}
		if er != nil {
			unix.Close(root)
			return parentFD{}, er
		}
		cur = next
	}
	if cur != root {
		unix.Close(root)
	}
	return parentFD{cur, parts[len(parts)-1]}, nil
}
func sameArtifact(a Artifact, st *unix.Stat_t) bool {
	return a.Dev == uint64(st.Dev) && a.Ino == st.Ino && a.Type == st.Mode&unix.S_IFMT
}
func syncFDs(a, b int) error {
	if err := unix.Fsync(a); err != nil {
		return fmt.Errorf("sync source: %w", err)
	}
	if err := unix.Fsync(b); err != nil {
		return fmt.Errorf("sync destination: %w", err)
	}
	return nil
}

// VerifyEmptyDirectory reads the captured directory itself, with no symlink
// traversal. The caller still parks by the same recorded inode under cleanup.
func (p TypedParker) VerifyEmptyDirectory(a Artifact) error {
	if err := p.validate(); err != nil {
		return err
	}
	root, ok := p.Roots[a.Root]
	if !ok || !managedName(a.Name) || a.Type != unix.S_IFDIR {
		return ErrTypedInventory
	}
	parent, err := openParent(root, a.Name, false)
	if err != nil {
		return err
	}
	defer unix.Close(parent.dir)
	fd, err := unix.Openat(parent.dir, parent.base, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), a.Name)
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if !sameArtifact(a, &st) {
		return ErrChanged
	}
	if names, err := f.Readdirnames(1); len(names) != 0 || !errors.Is(err, io.EOF) {
		return ErrChanged
	}
	return nil
}
