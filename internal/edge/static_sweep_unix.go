//go:build unix

package edge

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// Every version of a static site a box served stayed extracted under
// <cacheDir>/<acct>/<app>/ forever: annie-welding held 51 copies of the apt
// site, 20 GB of 59 (2026-10-25). The sweep that fixed that ran only at
// startup, before any handler existed, and annie filled to the cold-wake
// floor again on 2026-11-08 between two restarts. A running edge now sweeps
// too (staticTrees.run). Who may sweep is decided across processes by a
// lock:
//   - Every running edge holds a shared flock on staticLockName for its
//     life. A starting edge sweeps only if it can take it exclusively.
//   - A running edge cannot ask that again without letting go of its own
//     hold, which flock(2) does on a refused conversion (Astra review of
//     this change). So every edge also holds a shared record lock on the
//     file's first byte (recordLock, Linux only), taken before its startup
//     check, and a running sweep converts that one to exclusive, which
//     either succeeds or leaves the shared lock as it was. Only an edge
//     whose startup check found it alone sweeps while running: an edge from
//     before the record lock holds only the flock.
//   - An edge from before the lock takes none, so the first edge to create
//     the lock file never sweeps, at start or later: from the next start on,
//     every edge using the cache is known to take the lock. That rests on the
//     edge only running as carlos-edge.service, which systemd stops before
//     it starts the next (Paul's ruling, 2026-10-25, on Astra round 3).
//   - An edge that cannot hold the lock serves anyway and raises an ALERT
//     (Paul's ruling, same day): a lock-file fault must not take static
//     sites down, and the exposure needs a second edge starting beside it.
//
// Inside the process, staticTrees says what the handlers need: a sweep
// keeps every tree a live handler serves and leaves alone an app directory
// a handler is choosing a tree in (begin). In each app it also keeps the
// tree current names and the previous one, the newest other tree by mtime,
// which pointCurrent sets when a tree becomes current, and every tree a
// request is still being answered from (staticTrees.pin).
//
// Only entries the edge itself made are touched, recognised by name:
// release trees (<version>@<digest>, siteDirName), temp extractions
// (.extract-<n>, os.MkdirTemp's) and an earlier sweep's leftovers
// (.sweep-<name>-<n>), under account and app directories whose names are
// valid ones. Every release tree the sweep does not keep is renamed to a
// .sweep- name while the sweep holds the app directory, so no handler can
// select it afterwards (ensureExtracted then extracts a fresh, verified copy
// if a pointer names that version), and is removed with the debris.
const staticLockName = ".edge.lock"

var (
	extractTmpName = regexp.MustCompile(`^\.extract-[0-9]+$`)
	sweptName      = regexp.MustCompile(`^\.sweep-.+-[0-9]+$`)
)

// staticEntry is how the sweep reads one name in an app directory.
type staticEntry int

const (
	entryUnknown staticEntry = iota // not the edge's: never touched
	entryTree                       // a release tree, set aside unless current
	entryDebris                     // the edge's own leftovers: removed
)

func classifyStaticEntry(name string) staticEntry {
	if m := siteTreeName.FindStringSubmatch(name); m != nil && release.ValidVersion(m[1]) {
		return entryTree
	}
	if extractTmpName.MatchString(name) || sweptName.MatchString(name) {
		return entryDebris
	}
	// A pre-#253 tree keyed by a bare version is not swept: a bare name
	// cannot be told from an operator's directory (Astra round 3).
	return entryUnknown
}

// openStaticCache takes this process's lock on cacheDir and decides whether
// this start may sweep it, and returns the process's staticTrees (its lock
// held shared until the process exits, nil when none could be held). It
// enumerates and moves nothing (#1734, D6): that is the startup sweep's
// (startupSweep), which runs once the edge serves, as the running sweep
// does, under the record lock. A lock it cannot hold is an ALERT, not a
// refusal to serve: static sites stay up, and the only exposure is a second
// edge starting beside this one while it serves.
//
// Where there is no record lock (not Linux, or no OFD lock support), there
// is no safe exclusion after the bind, so this start sweeps nothing.
func openStaticCache(cacheDir string) *staticTrees {
	t := newStaticTrees(cacheDir)
	fail := func(f *os.File, err error) *staticTrees {
		log.Printf("ALERT: edge: static cache %s: no lock held (%v): not swept, and a second edge starting beside this one could sweep trees it serves", cacheDir, err)
		if f != nil {
			f.Close()
		}
		return t
	}
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return fail(nil, err)
	}
	path := filepath.Join(cacheDir, staticLockName)
	first := false
	lock, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		first = true
	} else if errors.Is(err, os.ErrExist) {
		lock, err = os.OpenFile(path, os.O_RDWR, 0o600)
	}
	if err != nil {
		return fail(nil, err)
	}
	// Before the startup check, so a running edge's sweep sees this one
	// from here on. It waits out a sweep in progress, which is brief.
	recorded := recordLock(lock, true, true) == nil
	fd := int(lock.Fd())
	if first {
		log.Printf("edge: static cache %s: first start with the lock; sweeping from the next start", cacheDir)
		if err := reshare(fd); err != nil {
			return fail(lock, err)
		}
		t.lock = lock
		return t
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		log.Printf("edge: static cache %s: another edge process serves from it; not swept this start", cacheDir)
		if err := reshare(fd); err != nil {
			return fail(lock, err)
		}
		t.lock = lock
		return t
	}
	if !recorded {
		// No record lock here (not Linux, or a filesystem without OFD
		// locks): once this start shares the lock nothing proves the cache
		// is still this edge's alone, so it is not swept, at start or
		// later (#1734 R8). Never before the bind.
		log.Printf("edge: static cache %s: no record lock; not swept", cacheDir)
	}
	t.periodic = recorded
	if err := reshare(fd); err != nil {
		return fail(lock, err)
	}
	t.lock = lock
	t.startDue = recorded
	return t
}

// sweepStaticCache is openStaticCache with the startup set-aside run at
// once and its removal and measure on a goroutine whose end closes the
// returned channel: the startup sweep in one call, for callers that do not
// serve (the tests of what the sweep keeps).
func sweepStaticCache(cacheDir string) (*staticTrees, <-chan struct{}) {
	t := openStaticCache(cacheDir)
	doomed := t.setAsideAtStart()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if removed := removeAll(doomed); removed > 0 {
			log.Printf("edge: static cache %s: swept %d entr(ies) at start", cacheDir, removed)
		}
		t.measure()
	}()
	return t, done
}

// setAsideAtStart is the startup sweep's set-aside, owed when this start
// found itself alone with the cache (openStaticCache): a set-aside under the
// record lock now, skipped (and left to the hourly sweep) when the record
// lock is not free. It returns the paths to remove, once.
func (t *staticTrees) setAsideAtStart() []string {
	if !t.startDue {
		return nil
	}
	t.startDue = false
	return t.setAsideExclusive()
}

// reshare takes (or takes back) the process's shared hold on the lock.
func reshare(fd int) error {
	var err error
	for range 5 {
		if err = syscall.Flock(fd, syscall.LOCK_SH); err == nil {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return err
}

// sweepCache is a running edge's sweep: only while no other edge holds the
// record lock, and only if this edge's startup check found it alone. It
// reports how many entries it removed.
func (t *staticTrees) sweepCache() int { return removeAll(t.setAsideExclusive()) }

// setAsideExclusive is a running sweep's set-aside: only while no other edge
// holds the record lock, and only if this edge's startup check found it
// alone. It returns the paths to remove.
func (t *staticTrees) setAsideExclusive() []string {
	if t.lock == nil || !t.periodic {
		return nil
	}
	if err := recordLock(t.lock, false, false); err != nil {
		log.Printf("edge: static cache %s: another edge process serves from it; not swept (%v)", t.cacheDir, err)
		return nil
	}
	doomed := setAside(t)
	if err := recordLock(t.lock, true, false); err != nil {
		log.Printf("ALERT: edge: static cache %s: record lock not made shared again (%v): no other edge can start a sweep check until this one exits", t.cacheDir, err)
	}
	return doomed
}

// setAside renames, in every <acct>/<app> directory, each release tree the
// sweep does not keep to a .sweep- name, and returns those paths and the
// edge's debris for removal. It holds t.mu for each app directory, so no
// handler can begin choosing a tree there meanwhile, and skips a directory
// a handler is already choosing in. It touches nothing it does not
// recognise.
func setAside(t *staticTrees) []string {
	var doomed []string
	accts, err := os.ReadDir(t.cacheDir)
	if err != nil {
		return nil
	}
	stamp := time.Now().UnixNano()
	app := func(appDir string) []string {
		// The app's own lock for the whole of its set-aside, t.mu only to
		// read what its handlers keep (#1734 R8): a handler choosing a tree
		// in this app waits (begin takes the same app lock), and every
		// other app's requests go on.
		al := t.appLock(appDir)
		al.Lock()
		defer al.Unlock()
		t.mu.Lock()
		keep, busy := t.keepLocked(appDir)
		t.mu.Unlock()
		if busy {
			return nil
		}
		if t.seam != nil {
			t.seam(appDir)
		}
		cur, _ := os.Readlink(filepath.Join(appDir, "current"))
		names, err := os.ReadDir(appDir)
		if err != nil {
			return nil
		}
		var trees, doomed []string
		var prev string
		var prevAt time.Time
		for _, n := range names {
			name := n.Name()
			path := filepath.Join(appDir, name)
			fi, err := os.Lstat(path)
			if err != nil || !fi.IsDir() || name == cur {
				continue
			}
			switch classifyStaticEntry(name) {
			case entryDebris:
				doomed = append(doomed, path)
			case entryTree:
				trees = append(trees, name)
				if prev == "" || fi.ModTime().After(prevAt) {
					prev, prevAt = name, fi.ModTime()
				}
			}
		}
		for _, name := range trees {
			if name == prev || keep[name] {
				continue
			}
			path := filepath.Join(appDir, name)
			to := filepath.Join(appDir, fmt.Sprintf(".sweep-%s-%d", name, stamp))
			if err := os.Rename(path, to); err != nil {
				log.Printf("edge: static cache: set aside %s: %v", path, err)
				continue
			}
			doomed = append(doomed, to)
		}
		return doomed
	}
	for _, a := range accts {
		if !a.IsDir() || !release.ValidAccount(a.Name()) {
			continue
		}
		apps, err := os.ReadDir(filepath.Join(t.cacheDir, a.Name()))
		if err != nil {
			continue
		}
		for _, ap := range apps {
			if !ap.IsDir() || !release.ValidApp(ap.Name()) {
				continue
			}
			doomed = append(doomed, app(filepath.Join(t.cacheDir, a.Name(), ap.Name()))...)
		}
	}
	return doomed
}
