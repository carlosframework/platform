package host

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// retiredUnits are units an earlier build installed and this one no longer
// ships: region HA's joining relay, removed with joining mode (region HA
// P1a). Bootstrap retires them so a box bootstrapped by that build does
// not keep them installed and enabled, and so does the hourly root adopt
// pass (ensureSystemUnits), for a box that left that build by a road that
// retired nothing (#454). Exact names only, never a pattern: a name here
// is disabled, stopped and deleted on every box.
var retiredUnits = []string{"carlos-system-join.path", "carlos-system-join.service"}

// retiredUnitLinks are the links `systemctl enable` made for a retired unit,
// relative to the unit directory, from the [Install] section of the last
// build that shipped it: carlos-system-join.path was WantedBy
// multi-user.target; carlos-system-join.service had no [Install] section.
var retiredUnitLinks = map[string][]string{
	"carlos-system-join.path": {"multi-user.target.wants/carlos-system-join.path"},
}

// retireUnits disables, stops and removes each unit under
// <root>/etc/systemd/system. A unit that is not installed is no error. On
// the live root ("/") the unit is disabled and stopped through systemctl
// first; on any root its file and every *.wants/ or *.requires/ link to it
// are removed, which is what disable does to a staging tree.
func retireUnits(root string, units []string) error {
	var live func(args ...string) error
	if filepath.Clean(root) == "/" {
		live = systemctl
	}
	_, err := retireUnitsIn(filepath.Join(root, "etc", "systemd", "system"), units, live)
	return err
}

// retireUnitsIn is retireUnits over one unit directory. A non-nil
// systemctl means the directory is the live one: an installed unit is
// disabled and stopped through it before its file goes, a failure leaves
// that unit (and every unit after it) on disk, and a daemon-reload follows
// when anything went. A nil systemctl is a staging tree: files and links
// only. It reports whether anything was removed.
func retireUnitsIn(unitDir string, units []string, systemctl func(args ...string) error) (bool, error) {
	removed := false
	for _, u := range units {
		if filepath.Base(u) != u || u == "." || u == ".." {
			return removed, fmt.Errorf("retire %q: not a unit name", u)
		}
		path := filepath.Join(unitDir, u)
		_, err := os.Lstat(path)
		installed := err == nil
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, fmt.Errorf("retire %s: %w", u, err)
		}
		if systemctl != nil && installed {
			if err := systemctl("disable", "--now", u); err != nil {
				return removed, fmt.Errorf("retire %s: %w", u, err)
			}
		}
		links, err := filepath.Glob(filepath.Join(unitDir, "*.wants", u))
		if err != nil {
			return removed, err
		}
		more, err := filepath.Glob(filepath.Join(unitDir, "*.requires", u))
		if err != nil {
			return removed, err
		}
		for _, p := range append(append(links, more...), path) {
			if err := os.Remove(p); err == nil {
				removed = true
			} else if !errors.Is(err, os.ErrNotExist) {
				return removed, fmt.Errorf("retire %s: %w", u, err)
			}
		}
	}
	if systemctl != nil && removed {
		return removed, systemctl("daemon-reload")
	}
	return removed, nil
}
