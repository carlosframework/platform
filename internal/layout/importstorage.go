package layout

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/provision"
)

// ImportPathsClear checks the installation paths before the journal grants
// rollback authority. Even a lone key, symlink or unfamiliar file blocks the
// swap. A prior rollback can leave empty instance directories behind.
func ImportPathsClear(dataDir, host string) (bool, error) {
	if !provision.ValidHostShape(host) || dataDir == "" {
		return false, os.ErrInvalid
	}
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	// Match HostsFromBoxListing's three levels of hidden entries, including
	// escrow, parked copies and hidden database artifacts. Do not descend into
	// other tenants' instance directories. Empty installation directories
	// have their own check below, including hashed instance IDs.
	held := false
	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == "." {
			return err
		}
		name := entry.Name()
		depth := strings.Count(path, "/") + 1
		if depth == 1 {
			if name == host || strings.HasPrefix(name, host+".") || strings.HasPrefix(name, host+"-") {
				held = true
				return fs.SkipAll
			}
			if !strings.HasPrefix(name, ".") || name == RawInstancesDir || name == ".offline-moves" {
				if entry.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
		}
		if slices.Contains(hiddenSegmentHosts(name), host) {
			held = true
			return fs.SkipAll
		}
		// WalkDir skips links. An inaccessible ledger or parking directory
		// cannot count as an empty one.
		if (path == ".escrow" || path == ".parked" || depth == 2 && strings.HasPrefix(path, ".parked/")) && !entry.IsDir() {
			held = true
			return fs.SkipAll
		}
		if depth == 3 && entry.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
	if err != nil || held {
		return false, err
	}
	for _, parent := range []string{"instances", RawInstancesDir, ".offline-moves"} {
		dir := provision.InstanceID(host)
		if parent == ".offline-moves" {
			dir = host
		}
		clear, err := emptyImportDir(root, parent, dir)
		if err != nil || !clear {
			return false, err
		}
	}
	return true, nil
}

func emptyImportDir(root *os.Root, parent, dir string) (bool, error) {
	path := filepath.Join(parent, dir)
	for _, p := range []string{parent, path} {
		info, err := root.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		if err != nil || !info.IsDir() {
			return false, err
		}
	}
	f, err := root.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	_, err = f.Readdirnames(1)
	if errors.Is(err, io.EOF) {
		return true, nil
	}
	return false, err
}
