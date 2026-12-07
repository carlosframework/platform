package edge

import (
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"sync/atomic"
	"time"
	"weak"
)

// siteTreeName is a release tree's directory name: siteDirName's
// <version>@<digest>.
var siteTreeName = regexp.MustCompile(`^(.+)@[0-9a-f]{64}$`)

// staticTrees is one edge process's record of the extracted static trees
// under its cache directory: which ones its handlers serve, which app
// directories a handler is choosing a tree in right now, and how big the
// trees it keeps are. The sweep (static_sweep_unix.go) reads it to know
// what it must not touch; the disk alert reads Largest.
//
// The startup sweep alone let annie-welding fill to the cold-wake floor on
// 2026-11-08: carlos-edge ran for a day while eight 2.6 GB apt releases
// shipped. A running edge therefore sweeps again after every swap a handler
// makes (a deploy or promote reaching this box) and every staticSweepEvery.
type staticTrees struct {
	cacheDir string
	// lock is this process's shared hold on <cacheDir>/.edge.lock, nil when
	// none could be held. periodic is whether this process may sweep after
	// startup: only when the lock file was already there at start, so every
	// edge that can be using the cache is known to take the lock.
	lock     *os.File
	periodic bool
	// startDue says this start found itself alone with the cache and owes
	// the startup set-aside under the record lock (setAsideAtStart), on the
	// goroutine that runs it once the edge serves (#1734).
	startDue bool
	// seam, when set, is called by the set-aside inside each app
	// directory's set-aside (its app lock held), and by the startup sweep
	// with "" once it is done. TEST SEAM: nil in production.
	seam func(appDir string)
	// apps is each app directory's lock (appLock), made on first use,
	// guarded by mu: held by a set-aside of that app and, briefly, by a
	// handler beginning to choose a tree there.
	apps map[string]*sync.Mutex

	mu sync.Mutex
	// sites are the handlers this edge has built. Weak: a handler the route
	// table dropped, with no request still holding it, goes away by itself.
	sites []weak.Pointer[staticSite]
	// busy counts, per app directory, the handlers choosing a tree there
	// (begin). The sweep leaves such a directory alone.
	busy map[string]int
	// pins counts, per tree path, the requests being answered from it
	// (pin): a handler that has swapped since no longer names their tree.
	pins map[string]int
	// sizes caches each kept tree's byte count by path: a tree never changes
	// once extracted.
	sizes   map[string]int64
	largest atomic.Int64

	kick chan struct{}
}

// staticSweepEvery is how often a running edge sweeps without a swap to
// prompt it, and staticSweepSettle how long it waits after a swap, so a
// burst of deploys costs one sweep.
const (
	staticSweepEvery  = time.Hour
	staticSweepSettle = 30 * time.Second
)

func newStaticTrees(cacheDir string) *staticTrees {
	return &staticTrees{
		cacheDir: cacheDir,
		busy:     map[string]int{},
		pins:     map[string]int{},
		sizes:    map[string]int64{},
		kick:     make(chan struct{}, 1),
	}
}

// register records a handler this edge built.
func (t *staticTrees) register(s *staticSite) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.sites) >= 64 && len(t.sites)%64 == 0 {
		t.pruneLocked()
	}
	t.sites = append(t.sites, weak.Make(s))
}

func (t *staticTrees) pruneLocked() {
	live := t.sites[:0]
	for _, w := range t.sites {
		if w.Value() != nil {
			live = append(live, w)
		}
	}
	clear(t.sites[len(live):])
	t.sites = live
}

// begin marks a handler choosing a tree in appDir: from its check of what is
// on disk to its swap of current and the record of what it serves. The
// returned func ends it.
func (t *staticTrees) begin(appDir string) func() {
	if t == nil {
		return func() {}
	}
	// Waits out a set-aside of this app only (setAside holds the app lock
	// across its directory work); other apps' set-asides never block it.
	al := t.appLock(appDir)
	al.Lock()
	t.mu.Lock()
	t.busy[appDir]++
	t.mu.Unlock()
	al.Unlock()
	return func() {
		t.mu.Lock()
		if t.busy[appDir]--; t.busy[appDir] <= 0 {
			delete(t.busy, appDir)
		}
		t.mu.Unlock()
	}
}

// appLock is appDir's lock, made on first use.
func (t *staticTrees) appLock(appDir string) *sync.Mutex {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.apps == nil {
		t.apps = map[string]*sync.Mutex{}
	}
	l, ok := t.apps[appDir]
	if !ok {
		l = &sync.Mutex{}
		t.apps[appDir] = l
	}
	return l
}

// pin holds the tree at path out of every sweep until the returned func
// is called. A handler pins while it holds its own lock, so the tree is
// one it still names when the pin is taken.
func (t *staticTrees) pin(path string) func() {
	if t == nil {
		return func() {}
	}
	t.mu.Lock()
	t.pins[path]++
	t.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			t.mu.Lock()
			if t.pins[path]--; t.pins[path] <= 0 {
				delete(t.pins, path)
			}
			t.mu.Unlock()
		})
	}
}

// swapped asks for a sweep: a handler has just moved to another tree.
func (t *staticTrees) swapped() {
	if t == nil {
		return
	}
	select {
	case t.kick <- struct{}{}:
	default:
	}
}

// keepLocked is what the sweep must leave in appDir besides current and
// previous: every tree a live handler serves there and every tree a request
// is being answered from. The caller holds mu and appDir's lock (setAside),
// and a busy directory is not swept at all.
func (t *staticTrees) keepLocked(appDir string) (keep map[string]bool, busy bool) {
	if t.busy[appDir] > 0 {
		return nil, true
	}
	keep = map[string]bool{}
	for _, w := range t.sites {
		s := w.Value()
		if s == nil || s.appDir() != appDir {
			continue
		}
		if name := s.serving.Load(); name != nil {
			keep[*name] = true
		}
	}
	for p := range t.pins {
		if filepath.Dir(p) == appDir {
			keep[filepath.Base(p)] = true
		}
	}
	return keep, false
}

// Largest is the byte count of the largest tree the last sweep kept, 0
// before one has measured.
func (t *staticTrees) Largest() int64 {
	if t == nil {
		return 0
	}
	return t.largest.Load()
}

// measure sizes every release tree left in the cache, reusing the count of
// a tree it has measured before.
func (t *staticTrees) measure() {
	seen := map[string]bool{}
	var largest int64
	accts, _ := os.ReadDir(t.cacheDir)
	for _, a := range accts {
		if !a.IsDir() {
			continue
		}
		apps, _ := os.ReadDir(filepath.Join(t.cacheDir, a.Name()))
		for _, ap := range apps {
			if !ap.IsDir() {
				continue
			}
			appDir := filepath.Join(t.cacheDir, a.Name(), ap.Name())
			names, _ := os.ReadDir(appDir)
			for _, n := range names {
				if !n.IsDir() || !siteTreeName.MatchString(n.Name()) {
					continue
				}
				p := filepath.Join(appDir, n.Name())
				seen[p] = true
				t.mu.Lock()
				size, ok := t.sizes[p]
				t.mu.Unlock()
				if !ok {
					size = treeBytes(p)
					t.mu.Lock()
					t.sizes[p] = size
					t.mu.Unlock()
				}
				largest = max(largest, size)
			}
		}
	}
	t.mu.Lock()
	for p := range t.sizes {
		if !seen[p] {
			delete(t.sizes, p)
		}
	}
	t.mu.Unlock()
	t.largest.Store(largest)
}

// treeBytes is the total size of the regular files under dir.
func treeBytes(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

func removeAll(doomed []string) int {
	removed := 0
	for _, p := range doomed {
		if err := os.RemoveAll(p); err != nil {
			log.Printf("edge: static cache: remove %s: %v", p, err)
			continue
		}
		removed++
	}
	return removed
}

// startupSweep is the startup sweep (#1734, D6): the set-aside this start
// owes (setAsideAtStart), its removal, and the first measure. run calls it
// first, once the edge serves; serving reads trees through the same
// staticTrees, so a handler choosing a tree or a request answered from one
// keeps it (keepLocked), exactly as for the running sweep.
func (t *staticTrees) startupSweep() {
	if removed := removeAll(t.setAsideAtStart()); removed > 0 {
		log.Printf("edge: static cache %s: swept %d entr(ies) at start", t.cacheDir, removed)
	}
	t.measure()
	if t.seam != nil {
		t.seam("")
	}
}

// run sweeps at start (startupSweep), after each swap (once the burst
// settles) and every staticSweepEvery, for the life of the process. The
// edge starts it once it serves.
func (t *staticTrees) run(every, settle time.Duration) {
	t.startupSweep()
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-t.kick:
			time.Sleep(settle)
			select {
			case <-t.kick:
			default:
			}
		case <-tick.C:
		}
		t.sweepOnce()
	}
}

// sweepOnce sets aside and removes what no handler needs (sweepCache, per
// platform), then measures what is left.
func (t *staticTrees) sweepOnce() {
	if removed := t.sweepCache(); removed > 0 {
		log.Printf("edge: static cache %s: swept %d entr(ies) no handler serves", t.cacheDir, removed)
	}
	t.measure()
}
