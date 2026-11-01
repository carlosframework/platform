//go:build unix

package hostfiles

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/carlosframework/platform/internal/layout/pubclass"
	"golang.org/x/sys/unix"
)

// RefuseSecretsAt walks beneath dir, the descriptor the caller already
// opened and will publish from, with the same no-follow primitives the
// walk SyncDirAt uses (handleOf, look with AT_SYMLINK_NOFOLLOW, openDir
// with O_NOFOLLOW and O_NONBLOCK, the tree's length cap), and returns an
// error wrapping pubclass.ErrSecretPath naming the first path (sorted walk
// order) whose class as host+"/"+rel is not App. It never reopens anything
// by pathname, reads no file's contents and writes nothing.
//
// It is the parked publishers' gate (durability 3a, Task 5): a moves
// prepared manifest, a claim's release flush and its files seed each run
// it before their first write, so none of them can carry the trio raw.
// A directory at a secret's name is refused as a file there would be (the
// classifier judges by name). Each entry is judged once, when it is met,
// so a deep tree costs one classification per entry, never one per
// ancestor (SyncDirAt's skip asks again for every directory above a path).
// The walk's own failures (a directory that cannot be listed, a path past
// the cap) are returned as they are: a tree that could not be read whole
// is never a pass.
func RefuseSecretsAt(ctx context.Context, dir *os.File, l pubclass.Layout, host string) error {
	root, err := handleOf(dir)
	if err != nil {
		return err
	}
	return refuseBeneath(ctx, root, "", func(rel string, isDir bool) error {
		if c := pubclass.Of(l, host, host+"/"+rel, isDir); c != pubclass.App {
			return fmt.Errorf("%w: %s/%s is %s", pubclass.ErrSecretPath, host, rel, c)
		}
		return nil
	})
}

// refuseBeneath is walkDir's descent with judge in place of skip and
// visit: every entry beneath d is judged once, and a directory is entered
// only through openDir. A name gone between the listing and the look is
// skipped; one that stops being a directory before it is opened was
// judged by its name already and is not entered.
func refuseBeneath(ctx context.Context, d *dirHandle, prefix string, judge func(rel string, isDir bool) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	names, err := d.names()
	if err != nil {
		return err
	}
	for _, name := range names {
		rel := name
		if prefix != "" {
			rel = prefix + "/" + name
		}
		st, err := d.look(name)
		if errors.Is(err, unix.ENOENT) {
			continue
		}
		if err != nil {
			return err
		}
		if err := withinTreeCap(rel); err != nil {
			return err
		}
		if err := judge(rel, isDir(st)); err != nil {
			return err
		}
		if !isDir(st) {
			continue
		}
		betweenLookAndOpen()
		sub, err := d.openDir(name)
		if err != nil {
			if errors.Is(err, unix.ENOENT) || notADirectory(err) {
				continue
			}
			return err
		}
		err = refuseBeneath(ctx, sub, rel, judge)
		sub.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
