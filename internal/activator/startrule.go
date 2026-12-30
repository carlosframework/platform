package activator

// The start rule (managed fleets 1b, rule 6; amadan #470). On a fleet of
// two or more boxes, the box that wins an instance's lease used to reuse
// whatever local database it had, however stale: an instance that moved
// to another box and back booted the copy it left behind. A labelled row
// (registry.Route.Assigned set, the record's FleetBoxAt) now starts only
// from:
//
//   - a local copy kept under its current assignment: the marker
//     <db>.assigned beside the database names rt.Assigned;
//   - a replica restored from the fleet bucket; or
//   - empty, only when its record has never moved between boxes
//     (rt.Moved false) and no set-aside copy of it exists on this box.
//
// A local copy under any other assignment, or under none, is SET ASIDE,
// NEVER DELETED: moved whole into <DataDir>/.superseded/<host>/<unix
// nanos>/ (built as <unix nanos>.partial and renamed when complete; on the
// nested layout the move goes through the raw instance directory, see
// setAsideSource). A
// set-aside copy, complete or partial, stays on disk as the standing
// reason to refuse an empty start, so a second wake and an agent restart
// refuse again. Nothing in this package deletes from .superseded: that is
// an operator's call.
//
// The check is local: no lock change and no extra bucket request. An
// unlabelled row (Assigned "") keeps today's behaviour exactly: no marker
// is read or written, nothing is set aside, nothing new is refused. An HA
// host restores by the HA rules (hawake.go), unchanged.

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

const (
	// AssignedMarkerSuffix names the marker beside a fleet row's database:
	// the assignment (rt.Assigned) its local copy was kept under.
	AssignedMarkerSuffix = ".assigned"
	// assignedMarkerMax bounds the marker read: an RFC 3339 nanosecond
	// time and a newline, in tenant-writable ground.
	assignedMarkerMax = 128
	// supersededDirName is the set-aside root under the box's DataDir.
	supersededDirName = ".superseded"
	// partialSuffix marks a set-aside entry whose move has not finished.
	partialSuffix = ".partial"
)

// ErrNothingToRestore is the start rule's refusal: a labelled row with no
// kept copy and no replica, whose record has moved or of which a copy was
// set aside on this box. The refusal is emptyStartRefusal (C43), naming
// the set-aside copies or "none".
var ErrNothingToRestore = errors.New("nothing to restore")

// emptyStartRefusal is the start rule's refusal of an empty start for a
// labelled row with no local copy and no replica (fleet record labels R2):
// the C43 words, wrapping ErrNothingToRestore. setAside names what was set
// aside on this box, newest first ("none" for a moved row with nothing set
// aside), so the operator's recovery starts from the refusal.
type emptyStartRefusal struct{ host, setAside string }

// nothingSetAside is setAside for a moved row with nothing set aside.
const nothingSetAside = "none"

func (r emptyStartRefusal) Error() string {
	// approved copy (C43), Luna review by Paul's delegation 2026-11-14
	return fmt.Sprintf("refusing to start %s empty: it was tied to this box and there is no saved copy to restore. set-aside copies: %s", r.host, r.setAside)
}

func (emptyStartRefusal) Unwrap() error { return ErrNothingToRestore }

// setAsideRename is the one move the set-aside makes, a seam for the
// interrupted-move test. It never replaces anything at the destination.
var setAsideRename = instancefs.RenameBetweenNoReplace

// durableSync fsyncs a directory, so the entries just created or renamed
// in it survive a power cut. A seam, so the tests can see the order of the
// barriers and fail one.
var durableSync = syncDirNoFollow

// syncDirNoFollow fsyncs dir, opened without following a symlink (the
// instance directory is the tenant's to write; instancekey.go's syncDir
// follows one). Unlike syncDirIfThere, a directory that is not there is
// an error: every directory this file syncs must exist.
func syncDirNoFollow(dir string) error {
	f, err := instancefs.OpenDirBeneath(dir, ".")
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// supersededHostDir is <DataDir>/.superseded/<host>. The DataDir is the
// agent's own root, never a tenant's instance directory, so a tenant
// cannot plant or remove the set-aside evidence.
func (b *ExecBackend) supersededHostDir(host string) (string, error) {
	if b.DataDir == "" || !filepath.IsAbs(b.DataDir) {
		return "", fmt.Errorf("%s: no absolute data directory to keep set-aside copies under (%q)", host, b.DataDir)
	}
	if host == "" || host == "." || host == ".." || strings.ContainsAny(host, `/\`) {
		return "", fmt.Errorf("%q is not a host a set-aside copy can be filed under", host)
	}
	return filepath.Join(filepath.Clean(b.DataDir), supersededDirName, host), nil
}

// supersededEntries lists the host's set-aside entries, complete and
// partial, oldest first (the names are unix nanoseconds). A host with no
// directory has none; any other read failure is returned, never "none".
func (b *ExecBackend) supersededEntries(host string) (string, []string, error) {
	dir, err := b.supersededHostDir(host)
	if err != nil {
		return "", nil, err
	}
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return dir, nil, nil
	}
	if err != nil {
		return dir, nil, err
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return dir, names, nil
}

// readAssignedMarker reads the marker beside dir/base: "" with absent true
// when there is none. Any other failure (a symlink, an oversized file, an
// I/O error) is returned: the caller refuses rather than guess.
func readAssignedMarker(dir, base string) (marker string, absent bool, err error) {
	m, absent, err := instancefs.ReadBeneathLimitOrAbsent(dir, base+AssignedMarkerSuffix, assignedMarkerMax)
	if err != nil || absent {
		return "", absent, err
	}
	return strings.TrimSpace(string(m)), false, nil
}

// localCopyNames lists what of the local copy at dir/base is present, in
// the order the set-aside moves it: the assignment marker first, so a move
// interrupted after it leaves a copy no later wake can keep; then the
// database and everything reconcileSeedMarker's purge would remove (WAL,
// SHM, both litestream metadata directories, the seed marker, a seed
// fetch's leftovers). data reports whether anything but the two markers is
// there: markers alone are no copy, and set nothing aside.
func localCopyNames(dir, base string) (present []string, data bool, err error) {
	names := []string{base + AssignedMarkerSuffix, base, base + "-wal", base + "-shm",
		base + "-litestream", ".activator-" + base + "-litestream", base + SeedMarkerSuffix}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, false, err
	}
	for _, e := range ents {
		if n := e.Name(); (strings.HasPrefix(n, ".seed-sd_") || strings.HasPrefix(n, ".seed-"+base+"-sd_")) && strings.Contains(n, ".tmp") {
			names = append(names, n)
		}
	}
	for _, n := range names {
		if _, err := os.Lstat(filepath.Join(dir, n)); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, false, err
		}
		present = append(present, n)
		if n != base+AssignedMarkerSuffix && n != base+SeedMarkerSuffix {
			data = true
		}
	}
	return present, data, nil
}

// reconcileAssignment runs on a labelled row before anything can count as
// a warm cache, be purged or be restored over. The local copy at dbPath is
// kept only when the marker beside it names rt.Assigned and the database
// is a regular file there. Otherwise whatever of the copy is present is
// moved into <DataDir>/.superseded/<host>/<unix nanos>.partial/, which is
// then renamed to drop .partial. A move that fails part way leaves the
// .partial directory (which counts as set aside) and fails the wake.
// Nothing is ever removed. An unlabelled row is not touched.
func (b *ExecBackend) reconcileAssignment(rt registry.Route, dbPath string) error {
	// Refuse set projections here; only the verified stateless launch path may bypass the database rules.
	if rt.FleetBoxes != "" {
		return ErrFenced
	}
	if rt.Assigned == "" {
		return nil
	}
	dir, base, err := splitDBPath(dbPath)
	if err != nil {
		return fmt.Errorf("%s: refusing to start: %w", rt.Host, err)
	}
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil // nothing of it on this box
	} else if err != nil {
		return fmt.Errorf("%s: refusing to start: %w", rt.Host, err)
	}
	marker, absent, err := readAssignedMarker(dir, base)
	if err != nil {
		return fmt.Errorf("%s: refusing to start: the assignment marker beside %s cannot be read: %w", rt.Host, dbPath, err)
	}
	if !absent && marker == rt.Assigned {
		fi, err := os.Lstat(dbPath)
		if err == nil && fi.Mode().IsRegular() {
			return nil // kept under the current assignment
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s: refusing to start: %w", rt.Host, err)
		}
	}
	present, data, err := localCopyNames(dir, base)
	if err != nil {
		return fmt.Errorf("%s: refusing to start: cannot list the local copy at %s: %w", rt.Host, dbPath, err)
	}
	if !data {
		return nil
	}
	why := fmt.Sprintf("kept under assignment %q, the record is now assigned %q", marker, rt.Assigned)
	if absent {
		why = fmt.Sprintf("no assignment marker, the record is assigned %q", rt.Assigned)
	} else if marker == rt.Assigned {
		why = "no database beside its marker"
	}
	entry, err := b.supersede(rt.Host, dir, present)
	if err != nil {
		return fmt.Errorf("%s: refusing to start: setting aside the local copy at %s (%s): %w", rt.Host, dbPath, why, err)
	}
	log.Printf("activator: %s: SET ASIDE the local copy at %s (%s): moved to %s, nothing deleted", rt.Host, dbPath, why, entry)
	return nil
}

// setAsideSource is the directory the set-aside moves a local copy out
// of. On the nested layout the instance directory is reached through a
// nosymfollow bind mount of the raw instance directory, and rename(2)
// refuses to cross mount points even within one filesystem (EXDEV), so a
// move from it into <DataDir>/.superseded can never succeed (found on a
// dev fleet box, v0.33.0: every wake of an unmarked copy was refused).
// When b.RawInstanceDir names a raw directory that is the same directory
// as dir, the copy moves out through it, which shares .superseded's
// mount. Anything else (the flat layout, no raw directory, a test's plain
// directory) moves from dir as before. The renames open both paths with
// no symlink resolution, as before.
func (b *ExecBackend) setAsideSource(host, dir string) string {
	if b.RawInstanceDir == nil {
		return dir
	}
	raw := b.RawInstanceDir(b.DataDir, host)
	if raw == "" || raw == dir {
		return dir
	}
	viaBind, errB := os.Lstat(dir)
	viaRaw, errR := os.Lstat(raw)
	if errB != nil || errR != nil || !viaBind.IsDir() || !viaRaw.IsDir() || !os.SameFile(viaBind, viaRaw) {
		return dir
	}
	return raw
}

// supersede moves names from dir into a new set-aside entry for host and
// returns the entry's final path. On a failure part way, what has moved
// stays in the .partial directory, whose path the error names.
//
// Durable in order, so that a power cut at any point leaves every file
// reachable under one of its two names and the evidence findable:
//
//  1. .superseded, <host> and <nanos>.partial are each created and their
//     parent synced (the data root, .superseded, <host>) before any data
//     moves, whether or not they already existed;
//  2. each file is renamed, then its source and destination directories
//     are synced before the next rename;
//  3. <nanos>.partial is renamed to <nanos>, then <host> is synced.
//
// Any barrier that fails fails the wake.
func (b *ExecBackend) supersede(host, dir string, names []string) (string, error) {
	hostDir, err := b.supersededHostDir(host)
	if err != nil {
		return "", err
	}
	root := filepath.Dir(hostDir)
	dataRoot := filepath.Dir(root)
	src := b.setAsideSource(host, dir)
	if _, err := instancefs.EnsureDirBeneath(dataRoot, supersededDirName, 0o700); err != nil {
		return "", err
	}
	if err := durableSync(dataRoot); err != nil {
		return "", fmt.Errorf("sync %s: %w", dataRoot, err)
	}
	if _, err := instancefs.EnsureDirBeneath(root, host, 0o700); err != nil {
		return "", err
	}
	if err := durableSync(root); err != nil {
		return "", fmt.Errorf("sync %s: %w", root, err)
	}
	var stamp string
	for i := 0; ; i++ {
		stamp = strconv.FormatInt(time.Now().UnixNano(), 10)
		err := os.Mkdir(filepath.Join(hostDir, stamp+partialSuffix), 0o700)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) || i >= 100 {
			return "", err
		}
		// The same nanosecond as an earlier entry: take the next one.
		time.Sleep(time.Microsecond)
	}
	partial := filepath.Join(hostDir, stamp+partialSuffix)
	if err := durableSync(hostDir); err != nil {
		// An empty .partial is left: it counts as set aside, which only
		// refuses an empty start, and nothing has moved.
		return partial, fmt.Errorf("sync %s: %w", hostDir, err)
	}
	// Changes only this box may have go aside with the files: their mark is
	// at the new place before the first of them moves.
	for _, n := range names {
		if err := lease.CopyOpenSave(filepath.Join(dir, n), filepath.Join(hostDir, stamp, n)); err != nil {
			return partial, fmt.Errorf("mark the unsaved changes at %s: %w", dir, err)
		}
	}
	for _, n := range names {
		if err := setAsideRename(src, n, partial, n); err != nil {
			return partial, fmt.Errorf("interrupted with part of it at %s: %w", partial, err)
		}
		for _, d := range []string{src, partial} {
			if err := durableSync(d); err != nil {
				return partial, fmt.Errorf("interrupted with part of it at %s: sync %s: %w", partial, d, err)
			}
		}
	}
	final := filepath.Join(hostDir, stamp)
	if err := setAsideRename(hostDir, stamp+partialSuffix, hostDir, stamp); err != nil {
		return partial, fmt.Errorf("moved to %s, which could not be marked complete: %w", partial, err)
	}
	if err := durableSync(hostDir); err != nil {
		return final, fmt.Errorf("moved to %s, whose directory could not be synced: %w", final, err)
	}
	return final, nil
}

// startAllowed is the one start rule. haveLocal reports a local copy kept
// under the current assignment (checked again here against its marker),
// restored a replica restored from the bucket. Either allows the start.
// For neither, an empty start is allowed only when the record has never
// moved and no set-aside copy of the host exists on this box; otherwise
// the answer wraps ErrNothingToRestore. A set-aside listing that cannot be
// read refuses. An unlabelled row is always allowed (today's behaviour).
// Every start path on a fleet box that would boot without a restored or
// kept copy calls it (TestEveryFreshBootPathConsultsTheRule).
func (b *ExecBackend) startAllowed(rt registry.Route, haveLocal, restored bool) error {
	// Refuse set projections here; only the verified stateless launch path may bypass the database rules.
	if rt.FleetBoxes != "" {
		return ErrFenced
	}
	if rt.Assigned == "" || restored {
		return nil
	}
	host := rt.Host
	if haveLocal {
		dbPath := b.pathsFor(rt).dbPath
		dir, base, err := splitDBPath(dbPath)
		if err != nil {
			return fmt.Errorf("%s: refusing to start: %w", host, err)
		}
		marker, absent, err := readAssignedMarker(dir, base)
		if err != nil {
			return fmt.Errorf("%s: refusing to start: the assignment marker beside %s cannot be read: %w", host, dbPath, err)
		}
		if absent || marker != rt.Assigned {
			return fmt.Errorf("%s: refusing to start: the local copy at %s is not kept under the current assignment %q (marker %q)", host, dbPath, rt.Assigned, marker)
		}
		return nil
	}
	dir, entries, err := b.supersededEntries(host)
	if err != nil {
		return fmt.Errorf("%s: refusing to start: cannot tell whether a copy of it was set aside on this box: %w", host, err)
	}
	if n := len(entries); n > 0 {
		// Newest first, so the copy an operator restores leads the list.
		paths := make([]string, 0, n)
		for i := n - 1; i >= 0; i-- {
			paths = append(paths, filepath.Join(dir, entries[i]))
		}
		return emptyStartRefusal{host: host, setAside: strings.Join(paths, ", ")}
	}
	if rt.Moved {
		return emptyStartRefusal{host: host, setAside: nothingSetAside}
	}
	return nil
}

// establishAssignment writes rt.Assigned to the marker beside dbPath,
// through a temp file in the same directory, fsync and rename, at the
// moment the local copy is established under the assignment (controller
// ruling, correcting "after the start"): right after a successful restore
// or seed placement, and when startAllowed permits an empty start, before
// the spawn. A kept matching copy needs no rewrite. So a spawn that fails
// after an empty start leaves a copy the next wake keeps, not one it sets
// aside and then refuses over. A failed restore establishes nothing. The
// instance directory is created first (0700, as the seed path and the
// restore create it) for an empty start, which has no database yet. A
// write that fails fails the wake, before anything runs. An unlabelled row
// writes nothing; HA hosts never reach it (restoreHA).
func (b *ExecBackend) establishAssignment(rt registry.Route, dbPath string) error {
	// Refuse set projections here; only the verified stateless launch path may bypass the database rules.
	if rt.FleetBoxes != "" {
		return ErrFenced
	}
	if rt.Assigned == "" {
		return nil
	}
	dir, base, err := splitDBPath(dbPath)
	if err != nil {
		return fmt.Errorf("%s: refusing to start: %w", rt.Host, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("%s: refusing to start: %w", rt.Host, err)
	}
	if err := writeDurable(dir, base+AssignedMarkerSuffix, []byte(rt.Assigned+"\n")); err != nil {
		return fmt.Errorf("%s: refusing to start: the assignment marker beside %s could not be written: %w", rt.Host, dbPath, err)
	}
	return nil
}

// writeDurable is instancefs.WriteAtomic (temp file, fsync, rename)
// followed by an fsync of the containing directory, so the rename itself
// survives a power cut. A local helper rather than a change to
// WriteAtomic's contract: its other callers (env and launch files, config
// renders, seed markers) are rewritten often and do not all want the
// directory sync.
func writeDurable(dir, name string, data []byte) error {
	if err := instancefs.WriteAtomic(dir, name, data, 0o600); err != nil {
		return err
	}
	if err := durableSync(dir); err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	return nil
}
