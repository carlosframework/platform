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
// site, 20 GB of 59 (2026-10-25). Sweeping on the serving path races the
// handlers that pick trees (Astra review of static-sweep), so the sweep
// runs once, at startup, before any handler exists, and only when no other
// edge process can be serving from this cache:
//   - Every running edge holds a shared flock on staticLockName for its
//     life. A starting edge sweeps only if it can take it exclusively.
//   - An edge from before this change takes no lock, so the first edge to
//     create the lock file sweeps nothing: from its next start on, every
//     edge using the cache is known to take the lock. That rests on the
//     edge only running as carlos-edge.service, which systemd stops before
//     it starts the next (Paul's ruling, 2026-10-25, on Astra round 3).
//   - An edge that cannot hold the lock serves anyway and raises an ALERT
//     (Paul's ruling, same day): a lock-file fault must not take static
//     sites down, and the exposure needs a second edge starting beside it.
//
// Only entries the edge itself made are touched, recognised by name:
// release trees (<version>@<digest>, siteDirName), temp extractions
// (.extract-<n>, os.MkdirTemp's) and an earlier sweep's leftovers
// (.sweep-<name>-<n>), under account and app directories whose names are
// valid ones. Each app keeps the tree
// its current link names. Every other release tree is renamed to a .sweep-
// name before the sweep returns, so no handler built after it can select
// it (ensureExtracted then extracts a fresh, verified copy if a pointer
// names that version), and is removed in the background with the debris.
const staticLockName = ".edge.lock"

var (
	siteTreeName   = regexp.MustCompile(`^(.+)@[0-9a-f]{64}$`)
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

// sweepStaticCache sweeps cacheDir if no other edge can be using it, and
// returns this process's lock on it, held shared until the process exits
// (nil when no lock could be held), and a channel closed once the
// background removal is done. A lock it cannot hold is an ALERT, not a
// refusal to serve: static sites stay up, and the only exposure is a second
// edge starting beside this one while it serves.
func sweepStaticCache(cacheDir string) (*os.File, <-chan struct{}) {
	done := make(chan struct{})
	fail := func(f *os.File, err error) (*os.File, <-chan struct{}) {
		log.Printf("ALERT: edge: static cache %s: no lock held (%v): not swept, and a second edge starting beside this one could sweep trees it serves", cacheDir, err)
		if f != nil {
			f.Close()
		}
		close(done)
		return nil, done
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
	fd := int(lock.Fd())
	shared := func() error {
		var err error
		for range 5 {
			if err = syscall.Flock(fd, syscall.LOCK_SH); err == nil {
				return nil
			}
			time.Sleep(200 * time.Millisecond)
		}
		return err
	}
	if first {
		log.Printf("edge: static cache %s: first start with the lock; sweeping from the next start", cacheDir)
		if err := shared(); err != nil {
			return fail(lock, err)
		}
		close(done)
		return lock, done
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		log.Printf("edge: static cache %s: another edge process serves from it; not swept this start", cacheDir)
		if err := shared(); err != nil {
			return fail(lock, err)
		}
		close(done)
		return lock, done
	}
	doomed := setAside(cacheDir)
	if err := shared(); err != nil {
		return fail(lock, err)
	}
	go func() {
		defer close(done)
		removed := 0
		for _, p := range doomed {
			if err := os.RemoveAll(p); err != nil {
				log.Printf("edge: static cache: remove %s: %v", p, err)
				continue
			}
			removed++
		}
		if removed > 0 {
			log.Printf("edge: static cache %s: swept %d entr(ies) no app's current link names", cacheDir, removed)
		}
	}()
	return lock, done
}

// setAside renames, in every <acct>/<app> directory, each release tree the
// current link does not name to a .sweep- name, and returns those paths and
// the edge's debris for removal. It touches nothing it does not recognise.
func setAside(cacheDir string) []string {
	var doomed []string
	accts, err := os.ReadDir(cacheDir)
	if err != nil {
		return nil
	}
	stamp := time.Now().UnixNano()
	for _, a := range accts {
		if !a.IsDir() || !release.ValidAccount(a.Name()) {
			continue
		}
		apps, err := os.ReadDir(filepath.Join(cacheDir, a.Name()))
		if err != nil {
			continue
		}
		for _, ap := range apps {
			if !ap.IsDir() || !release.ValidApp(ap.Name()) {
				continue
			}
			appDir := filepath.Join(cacheDir, a.Name(), ap.Name())
			cur, _ := os.Readlink(filepath.Join(appDir, "current"))
			names, err := os.ReadDir(appDir)
			if err != nil {
				continue
			}
			for _, n := range names {
				name := n.Name()
				path := filepath.Join(appDir, name)
				if name == cur {
					continue
				}
				fi, err := os.Lstat(path)
				if err != nil || !fi.IsDir() {
					continue
				}
				switch classifyStaticEntry(name) {
				case entryDebris:
					doomed = append(doomed, path)
				case entryTree:
					to := filepath.Join(appDir, fmt.Sprintf(".sweep-%s-%d", name, stamp))
					if err := os.Rename(path, to); err != nil {
						log.Printf("edge: static cache: set aside %s: %v", path, err)
						continue
					}
					doomed = append(doomed, to)
				}
			}
		}
	}
	return doomed
}
