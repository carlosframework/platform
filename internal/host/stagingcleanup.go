package host

import (
	"path/filepath"

	"github.com/carlosframework/platform/internal/safefile"
)

// reapStagingWrites runs before a pass needs free space for its own writes.
// Production callers run as root, so service-owned scratch is never removed.
func reapStagingWrites(opt, data, etc string, logf func(string, ...any)) {
	roots := []string{opt, data}
	if opt != "" {
		// Descendant traversal refuses mount crossings. Open known writer
		// roots separately too, for boxes with a dedicated versions disk.
		roots = append(roots, filepath.Join(opt, "versions"), filepath.Join(opt, "staging"),
			filepath.Join(systemRootDir(opt), "staging"))
	}
	if etc != "" {
		roots = append(roots, filepath.Join(etc, "carlos"), filepath.Join(etc, "systemd", "system"),
			filepath.Join(etc, "systemd", "journald.conf.d"), filepath.Join(etc, "sysusers.d"),
			filepath.Join(etc, "tmpfiles.d"))
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		if err := safefile.Reap(root); err != nil {
			logf("staging cleanup: %s: %v", root, err)
		}
	}
}
