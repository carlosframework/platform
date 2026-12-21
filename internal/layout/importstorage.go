package layout

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/provision"
)

// configEnvName is config sync's flat file suffix (appconfig.configEnvSuffix).
const configEnvName = ".config.env"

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
			// The route's rendered config is the one flat file an importable
			// route may carry: config sync writes <host>.config.env for an
			// opted-in address-backed route (appconfig.SyncExec), which is
			// exactly the route an import replaces. It is config, never
			// tenant data, and nothing restores it into the new instance. It
			// stays where it is across the swap, so an abort finds the
			// original route's config as it was (#2040). The import refuses
			// a host where a route <host>.config exists, whose instance env
			// has the same name (swapImport). Only a regular file: a link
			// still refuses.
			if name == host+configEnvName && entry.Type().IsRegular() {
				return nil
			}
			if name == host || strings.HasPrefix(name, host+".") || strings.HasPrefix(name, host+"-") {
				held = true
				return fs.SkipAll
			}
			// An offline move's own entries (pubclass.IsMoveArtifact) are
			// never descended into: what is inside one is a copy of the
			// host it parked or staged for, never another host's storage,
			// and an unreadable one must not fail every other host's
			// check. The move's host keeps .offline-moves/<host>/.
			if !strings.HasPrefix(name, ".") || name == RawInstancesDir || name == ".offline-moves" || pubclass.IsMoveArtifact(name) {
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
