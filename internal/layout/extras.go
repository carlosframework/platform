package layout

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The entries an app makes for itself (discussion #256).
//
// The plan's nine artifacts are the files the PLATFORM names for a host.
// A flat instance was started with cwd / and `--db /data/<host>.db`, and
// an app that derives a directory from its database path makes more:
// bdn/ips kept /data/<host>/instance.key and /data/<host>/report.token
// and a /data/<host>-blobs directory beside its database. The first
// migration moved the nine names and left those behind, the app started
// nested, looked for them under its new database's directory, found
// nothing, and minted a fresh key. Three apps did, on the flagship, on
// the first day.
//
// So a move to nested takes every entry in the data directory that the
// flat layout's naming rules make the host's, into the instance
// directory at the same relative name, where `filepath.Dir(dbPath)` now
// points (nested the database is <instance dir>/<host>.db, and the
// instance sees that directory as /data/instances/<iid>); a revert brings
// the same names back. Nothing the host could own is left behind
// silently: an entry that cannot be moved safely refuses the move with
// its name in the reason. These entries are scanned, not derived, so they
// are recorded in the journal by name and re-derived from the host and
// the name on recovery; a name a journal records must still pass the
// same rules (extraNameOK), so a journal cannot name a move the pass
// would not have chosen itself.
//
// The naming rules are the flat layout's own. A file is <host>'s when it
// is <host> itself, <host> plus a dot or a dash and more (<host>.db,
// <host>-sidecar.env, <host>-blobs), or the activator's own prefix form
// of those (.activator-<host>.db-litestream). A name can match more than
// one host on the box (`a.b.oncarlos.com-x` is `a.b.oncarlos.com` plus
// `-x`, and also the host `a.b.oncarlos.com-x` itself), so an entry
// belongs to the LONGEST host on the box whose rule it matches, and a
// pass moves only what belongs to its own host. That is exact for every
// host the box has a row for. A name that matches no row is not moved by
// anyone and is reported (UnattributedEntries), because a shared
// directory such as /data/blobs, written by every flat app whose cwd was
// /, cannot be given to one host.

// belongsTo reports whether name is one the flat layout's rules make
// host's: the host itself, or the host with a platform or app suffix.
func belongsTo(name, host string) bool {
	if name == host {
		return true
	}
	for _, prefix := range []string{host + ".", host + "-", ".activator-" + host + ".", ".activator-" + host + "-"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// ownerOf is the longest host among hosts whose rules name matches, or
// "" when none does.
func ownerOf(name string, hosts []string) string {
	owner := ""
	for _, h := range hosts {
		if len(h) > len(owner) && belongsTo(name, h) {
			owner = h
		}
	}
	return owner
}

// fixedNames is the base names of the plan's platform-named artifacts
// (the same on both sides of a move; the socket is never a file the pass
// moves and has a different name nested, so it is left out).
func fixedNames(p *Plan) map[string]bool {
	names := map[string]bool{}
	for _, a := range p.Artifacts {
		if a.Extra || a.Name == "socket" {
			continue
		}
		names[filepath.Base(a.Src)] = true
		names[filepath.Base(a.Dst)] = true
	}
	return names
}

// extraNameOK is the rule a recorded or scanned extra name must pass: one
// path element, not one of the plan's own names, and host's by belongsTo.
// It is what keeps a journal from being an instruction (design §3.3): a
// name that fails it is refused however it got into the journal.
func extraNameOK(p *Plan, name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return fmt.Errorf("layout: %s: %q is not a file name", p.Host, name)
	}
	if fixedNames(p)[name] {
		return fmt.Errorf("layout: %s: %q is one of the move's own names, not an extra", p.Host, name)
	}
	if !belongsTo(name, p.Host) {
		return fmt.Errorf("layout: %s: %q is not named for the host", p.Host, name)
	}
	return nil
}

// extraDirs is where a host's extra entries are before and after this
// plan's move: the data directory and the raw instance directory, in the
// plan's direction.
func (p *Plan) extraDirs() (src, dst string) {
	flat, nested := p.DataDir, rawInstanceDir(p.DataDir, p.Host)
	if p.Mode == ModeFlat {
		return nested, flat
	}
	return flat, nested
}

// AddExtras appends the named entries to the plan as extra artifacts,
// present, at their source and destination for the plan's direction.
// Each name must pass extraNameOK, and no name twice.
func (p *Plan) AddExtras(names []string) error {
	src, dst := p.extraDirs()
	seen := map[string]bool{}
	for _, a := range p.Artifacts {
		if a.Extra {
			seen[a.Name] = true
		}
	}
	for _, name := range names {
		if err := extraNameOK(p, name); err != nil {
			return err
		}
		if seen[name] {
			return fmt.Errorf("layout: %s: extra %q listed twice", p.Host, name)
		}
		seen[name] = true
		p.Artifacts = append(p.Artifacts, Artifact{
			Name: name, Src: filepath.Join(src, name), Dst: filepath.Join(dst, name),
			Extra: true, Present: true,
		})
	}
	return nil
}

// ExtraNames is the names of the plan's extra artifacts, in plan order.
func (p *Plan) ExtraNames() []string {
	var names []string
	for _, a := range p.Artifacts {
		if a.Extra {
			names = append(names, a.Name)
		}
	}
	return names
}

// ScanExtras lists the entries in the plan's source directory that belong
// to the host and that the plan does not already name, sorted. hosts is
// every host with a row on the box; an entry a longer host's rule also
// matches is that host's and is left alone. An entry whose destination is
// already taken is a refusal naming both, never a choice: on a migration
// the destination check has just cleared the instance directory of
// everything the plan did not name, so a taken destination was planted
// since (a hold, like any planted destination); on a revert it is a flat
// file the pass will not overwrite.
//
// The scan runs under the fence, with the host stopped, so the listing is
// the whole of what the app made; and inside the serialized section with
// the journal write, so what it records is what the journal records.
func ScanExtras(p *Plan, hosts []string) ([]string, error) {
	src, dst := p.extraDirs()
	entries, err := os.ReadDir(src)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("layout: %s: list %s: %w", p.Host, src, err)
	}
	fixed := fixedNames(p)
	all := append([]string{p.Host}, hosts...)
	var names []string
	for _, e := range entries {
		name := e.Name()
		if fixed[name] || !belongsTo(name, p.Host) || ownerOf(name, all) != p.Host {
			continue
		}
		taken, err := lstatPresent(filepath.Join(dst, name))
		if err != nil {
			return nil, fmt.Errorf("layout: %s: %w", p.Host, err)
		}
		if taken {
			return nil, fmt.Errorf("layout: %s: %s exists at both %s and %s; refusing to choose", p.Host, name, filepath.Join(src, name), filepath.Join(dst, name))
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// platformNames are the entries the platform itself keeps directly under
// the data directory. UnattributedEntries leaves them out of its report.
var platformNames = map[string]bool{
	"registry.db": true, "registry.db-wal": true, "registry.db-shm": true,
	"instances": true, ".instances": true, "layout": true, "system": true,
	"moves": true, ".moves": true, ".hostexec": true, "litestream.env": true,
	"lost+found": true,
}

// UnattributedEntries lists the entries directly under dataDir that no
// host on the box owns and that are not the platform's own: what a flat
// app wrote relative to its working directory, which was /, or under a
// name of its own choosing. The pass cannot move these, because it
// cannot tell whose they are (a /data/blobs that several apps wrote into
// is the live example), so it reports them for an operator to place by
// hand. Sorted; nil when there are none.
func UnattributedEntries(dataDir string, hosts []string) []string {
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if platformNames[name] || ownerOf(name, hosts) != "" {
			continue
		}
		out = append(out, filepath.Join(dataDir, name))
	}
	sort.Strings(out)
	return out
}
