package hostfiles

import (
	"context"
	"fmt"
	"io"
	"path"
	"sort"
)

type fileState int

const (
	fileOK fileState = iota
	fileTorn
	fileGone
	fileNotRegular
	fileTooLarge
	fileUnreadable
	fileRetry
)

// Test seams. betweenLookAndOpen runs after something has been inspected
// and before it is opened; readAll is the one place file contents are read.
var (
	betweenLookAndOpen = func() {}
	readAll            = io.ReadAll
)

// SyncStats reports one pass. Retry lists regular files replaced between
// the look and the open: nothing was read and nothing staged for them this
// pass. Torn lists files staged from a read during which the file changed,
// so their staged bytes may be an inconsistent image.
type SyncStats struct {
	Published, Deleted               int
	TooLarge, NotRegular, Unreadable []string
	Retry, Torn                      []string
}

// skipped reports whether rel, or any directory above it, is excluded.
func skipped(skip func(string, bool) bool, rel string, isDir bool) bool {
	if skip == nil {
		return false
	}
	if skip(rel, isDir) {
		return true
	}
	for dir := path.Dir(rel); dir != "."; dir = path.Dir(dir) {
		if skip(dir, true) {
			return true
		}
	}
	return false
}

// SyncDir stages every difference between dir and the manifest: changed
// and new regular files, and a tombstone for each manifest path that is
// no longer there. It does not commit. skip, when non-nil, excludes a
// relative path and, for a directory, everything under it; an excluded
// path is left exactly as the manifest has it.
//
// A tombstone needs proof of absence. A file that exists but could not be
// read keeps its manifest entry and is reported in Unreadable. A root
// that cannot be opened is an error and stages nothing: an unreadable
// directory is not an empty one.
func SyncDir(ctx context.Context, p *Publisher, dir string, skip func(rel string, isDir bool) bool) (SyncStats, error) {
	root, err := openTree(dir)
	if err != nil {
		return SyncStats{}, fmt.Errorf("hostfiles: sync %s: %w", dir, err)
	}
	defer root.Close()
	return syncRoot(ctx, p, root, skip)
}

func syncRoot(ctx context.Context, p *Publisher, root *dirHandle, skip func(rel string, isDir bool) bool) (SyncStats, error) {
	var st SyncStats
	seen := map[string]bool{}
	err := syncTree(root, p, skip, func(d *dirHandle, name, rel string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		body, mode, state, err := readStable(d, name)
		if err != nil {
			return err
		}
		switch state {
		case fileGone:
			return nil
		case fileNotRegular:
			st.NotRegular = append(st.NotRegular, rel)
			return nil
		case fileUnreadable:
			seen[rel] = true // it exists: keep what the manifest has
			st.Unreadable = append(st.Unreadable, rel)
			return nil
		case fileRetry:
			seen[rel] = true // replaced mid-look: the next scan reads it
			st.Retry = append(st.Retry, rel)
			return nil
		case fileTooLarge:
			seen[rel] = true
			st.TooLarge = append(st.TooLarge, rel)
			return p.StageSkipped(rel, "too-large")
		}
		seen[rel] = true
		before := p.pending()
		if err := p.Stage(ctx, rel, body, mode, state == fileTorn); err != nil {
			return err
		}
		if p.pending() != before {
			st.Published++
		}
		if state == fileTorn {
			st.Torn = append(st.Torn, rel)
		}
		return nil
	})
	if err != nil {
		return st, fmt.Errorf("hostfiles: sync %s: %w", root.Name(), err)
	}
	for _, rel := range p.Paths() {
		if seen[rel] || skipped(skip, rel, false) {
			continue
		}
		if err := p.StageDelete(rel); err != nil {
			return st, err
		}
		st.Deleted++
	}
	sort.Strings(st.TooLarge)
	sort.Strings(st.NotRegular)
	sort.Strings(st.Unreadable)
	sort.Strings(st.Retry)
	sort.Strings(st.Torn)
	return st, nil
}
