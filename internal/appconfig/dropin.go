// The drop-in a stamped route's unit reads its config through (spec §3.2):
// <root>/<unit>.d/zz-carlos-env.conf, marker-owned, carrying a reset and
// TWO EnvironmentFile lines, the base file then the rendered bundle
// (console config design §4.1); and beside it carlos-env.pending, the record
// that the unit owes a daemon-reload and (while it is still owned) a
// restart. Everything here is a pure file operation with no systemd in it,
// so the pass's protocol (unitsync.go) is testable with a temp dir.
package appconfig

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// DropInFile sorts after override.conf and every conventionally named
	// drop-in; with the reset line that ordering is belt and braces.
	DropInFile = "zz-carlos-env.conf"
	// PendingFile is not a .conf on purpose: systemd ignores it.
	PendingFile = "carlos-env.pending"
	// dropInMarker is the first line of every drop-in this package writes,
	// and the ONLY evidence it accepts before replacing or removing one.
	dropInMarker = "# Managed by carlos: config delivery for the route naming this unit."
)

func dropInDir(root, unit string) string { return filepath.Join(root, unit+".d") }

// renderDropIn: the reset line hands the unit's EnvironmentFile list to
// carlos whole (spec §3.2, codex R2-8); then the unit's base file (console
// config design §4.1: root's at provisioning, never carlos's) and the
// rendered bundle, in that order, each with the '-' prefix so an absent
// file is not a start failure. A unit with no base file is unchanged by
// the base line.
func renderDropIn(envDir, baseDir, unit, host string) []byte {
	return []byte(dropInMarker + "\n" +
		"# Edit the route's config with `carlos env` / `carlos secrets`, not this file.\n" +
		"[Service]\n" +
		"EnvironmentFile=\n" +
		"EnvironmentFile=-" + baseEnvPath(baseDir, unit) + "\n" +
		"EnvironmentFile=-" + filepath.Join(envDir, host+".env") + "\n")
}

// ensureDropInDir creates <unit>.d if absent and refuses to use it if it
// is not a plain directory: a symlinked drop-in directory would let a root
// write land somewhere else (spec §3.2 rail; codex R1-2, R2-1).
func ensureDropInDir(ops *UnitOps, unit string) error {
	dir := dropInDir(ops.DropInRoot, unit)
	st, err := os.Lstat(dir)
	switch {
	case err == nil:
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink; refusing to write through it", dir)
		}
		if !st.IsDir() {
			return fmt.Errorf("%s exists and is not a directory", dir)
		}
	case os.IsNotExist(err):
		if err := os.Mkdir(dir, 0o755); err != nil {
			return err
		}
	default:
		return err
	}
	// Before any write into it: the directory and every directory above
	// it root-owned and not group- or other-writable, no symlink on the
	// path (invariant C; census E3).
	return trustedDir(ops, dir)
}

// dirIsPlain is ensureDropInDir's check without the mkdir, for readers.
func dirIsPlain(dir string) bool {
	st, err := os.Lstat(dir)
	return err == nil && st.IsDir() && st.Mode()&os.ModeSymlink == 0
}

// readDropIn reads <unit>.d/zz-carlos-env.conf through rootRead (invariant
// C): a symlinked directory or file, a file not owned by the trusted uid or
// writable by others, is an error, never a drop-in.
func readDropIn(ops *UnitOps, unit string) (cur []byte, exists, marked bool, err error) {
	cur, err = rootRead(ops, filepath.Join(dropInDir(ops.DropInRoot, unit), DropInFile))
	if err != nil {
		if err == errNoFile {
			return nil, false, false, nil
		}
		return nil, false, false, err
	}
	first, _, _ := bytes.Cut(cur, []byte("\n"))
	return cur, true, string(first) == dropInMarker, nil
}

func writeDropIn(root, unit string, rendered []byte) error {
	path := filepath.Join(dropInDir(root, unit), DropInFile)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, rendered, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func removeDropIn(root, unit string) error {
	err := os.Remove(filepath.Join(dropInDir(root, unit), DropInFile))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func pendingPath(root, unit string) string { return filepath.Join(dropInDir(root, unit), PendingFile) }

func writePending(root, unit string) error {
	return os.WriteFile(pendingPath(root, unit), []byte("reload and restart owed\n"), 0o644)
}

func removePending(root, unit string) error {
	err := os.Remove(pendingPath(root, unit))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func hasPending(root, unit string) bool {
	_, err := os.Lstat(pendingPath(root, unit))
	return err == nil
}

// unitDirs lists <unit> for every plain <unit>.d directory under root;
// symlinked or non-directory entries are returned in skipped and never
// entered (codex R2-1).
func unitDirs(root string) (units, skipped []string) {
	ents, err := os.ReadDir(root)
	if err != nil {
		return nil, nil
	}
	for _, e := range ents {
		name := e.Name()
		if !strings.HasSuffix(name, ".service.d") {
			continue
		}
		unit := strings.TrimSuffix(name, ".d")
		if !dirIsPlain(filepath.Join(root, name)) {
			skipped = append(skipped, unit)
			continue
		}
		units = append(units, unit)
	}
	sort.Strings(units)
	sort.Strings(skipped)
	return units, skipped
}

// listMarkedDropIns: units whose plain <unit>.d holds a marker-bearing
// drop-in. An unmarked file at the path is not carlos's and is not listed.
// unreadable carries the units whose drop-in file exists but could not be
// read (permission denied, a directory where the file should be, ...),
// keyed to the error that readDropIn returned: those units are neither
// listed nor silently dropped — the caller decides what "unreadable" means
// for its own pass (reapDropIns: not reaped).
func listMarkedDropIns(ops *UnitOps) (units, skipped []string, unreadable map[string]error) {
	dirs, skipped := unitDirs(ops.DropInRoot)
	for _, u := range dirs {
		_, exists, marked, err := readDropIn(ops, u)
		if err != nil {
			if unreadable == nil {
				unreadable = map[string]error{}
			}
			unreadable[u] = err
			continue
		}
		if exists && marked {
			units = append(units, u)
		}
	}
	return units, skipped, unreadable
}

// dropInEnvHost is the host whose env file a carlos drop-in loads: the
// last EnvironmentFile line names <envDir>/<host>.env (renderDropIn), and a
// unit keeps loading that file until the drop-in is reaped, whatever the
// declaration or the registry say meanwhile (census R3-E1). "" for a
// drop-in that names no such file.
func dropInEnvHost(cur []byte, envDir string) string {
	host := ""
	for _, line := range strings.Split(string(cur), "\n") {
		p, ok := strings.CutPrefix(line, "EnvironmentFile=-")
		if !ok || filepath.Dir(p) != envDir || !strings.HasSuffix(p, ".env") {
			continue
		}
		host = strings.TrimSuffix(filepath.Base(p), ".env")
	}
	return host
}

// referencedEnvHosts: for every marker-bearing drop-in that still exists,
// the host whose env file it loads, keyed to its unit. Read through the
// trusted reader; a drop-in that cannot be read references nothing here,
// and its unit is not reaped either (listMarkedDropIns).
func referencedEnvHosts(ops *UnitOps, envDir string) map[string]string {
	out := map[string]string{}
	units, _, _ := listMarkedDropIns(ops)
	for _, unit := range units {
		cur, _, _, err := readDropIn(ops, unit)
		if err != nil {
			continue
		}
		if host := dropInEnvHost(cur, envDir); host != "" {
			out[host] = unit
		}
	}
	return out
}

// listPending: units whose plain <unit>.d holds a pending marker.
func listPending(root string) []string {
	dirs, _ := unitDirs(root)
	var out []string
	for _, u := range dirs {
		if hasPending(root, u) {
			out = append(out, u)
		}
	}
	return out
}

var errNotOurs = errors.New("not carlos's file")
