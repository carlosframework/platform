package edge

// How a static handler keeps up with its channel (#1964). A refresh reads the
// channel pointer and, when it has moved, downloads and extracts the release
// it names. It runs on a goroutine and a context of its own, one at a time
// per handler: a release far from its bucket takes longer to download than
// many clients wait, and when the download was one visitor's request, the
// visitor hanging up cancelled it and the next try was a minute away. The
// handler's lock is never held across it, so requests go on being answered
// from the release already here.
//
// Two things start one: a request that finds the last check older than the
// recheck window, and the change index saying that something in the app moved
// (followStaticMoves), which is how a promote reaches every edge in seconds.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"runtime/debug"
	"time"
	"weak"

	"github.com/carlosframework/platform/internal/release"
)

const (
	// staticPatience is how long a request whose check is due waits for the
	// refresh before it is answered from the release already here. A pointer
	// read from another continent fits in it, so a site with few visitors
	// shows each one the current release.
	staticPatience = time.Second
	// staticStall ends a refresh whose store read has gone this long without
	// an answer or another byte, and staticRefreshMax one that has taken this
	// long altogether: while it runs, no other starts.
	staticStall      = 30 * time.Second
	staticRefreshMax = 30 * time.Minute
	// staticRetryFirst is the wait after a failed refresh. It doubles with
	// each failure in a row, up to the recheck window.
	staticRetryFirst = 2 * time.Second
	// staticFollowEvery is how often the edge compares its static handlers
	// with the change index, and staticPollAge how old the last good read of
	// the index may be before it reads the index itself: the agent's loops
	// share the watch and poll about every 2 s, except during a long pass.
	staticFollowEvery = 2 * time.Second
	staticPollAge     = 3 * time.Second
)

// errStaticStall is a store read that stopped answering.
var errStaticStall = errors.New("the store stopped answering")

// staticRefresh is one refresh. err is set before done closes.
type staticRefresh struct {
	started time.Time
	done    chan struct{}
	err     error
}

// currentDir returns the tree to serve this request from AND the version it
// holds. Inside the recheck window that is the one in memory. Past it, a
// refresh starts (or the one running is joined) and the request waits for it,
// but no longer than patience, nor than its own context. A refresh that fails
// or takes longer NEVER takes down a site that was already serving: the
// cached version keeps answering. Only a handler that has never resolved
// (nothing safe to serve) waits for as long as the client does, and errors
// out; the same error answers everyone who asks within staticRetryFirst of
// the failure, so a busy site that cannot start does not hammer its bucket.
//
// The version comes back with the dir rather than being read off s.version
// afterwards so ServeHTTP can stamp X-Carlos-Version without re-taking mu (and
// without the window in between, where a concurrent refresh could swap
// s.version and make the header describe a different tree than the one served).
// The tree's redirect rules come back with it for the same reason.
//
// The tree comes back pinned against the sweep, taken while mu is held so
// it is one this handler still names; the caller releases it when done.
func (s *staticSite) currentDir(ctx context.Context) (servedTree, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.version != "" && s.recheck > 0 {
		if time.Since(s.checkedAt) < s.windowLocked() {
			return s.servedLocked(), nil
		}
		rf, _ := s.refreshLocked()
		s.awaitLocked(ctx, rf, s.patience-time.Since(rf.started))
		return s.servedLocked(), nil
	}
	if s.recheck > 0 && s.refresh == nil && s.failed != nil && time.Since(s.checkedAt) < staticRetryFirst {
		return servedTree{}, s.failed
	}
	rf, began := s.refreshLocked()
	s.awaitLocked(ctx, rf, staticRefreshMax)
	if s.recheck == 0 && !began && ctx.Err() == nil {
		// Every request re-checks: the refresh joined may have read the
		// pointer before this request came in.
		rf, _ = s.refreshLocked()
		s.awaitLocked(ctx, rf, staticRefreshMax)
	}
	if s.version != "" {
		return s.servedLocked(), nil
	}
	select {
	case <-rf.done:
		return servedTree{}, rf.err
	default:
		return servedTree{}, fmt.Errorf("first release still downloading: %w", context.Cause(ctx))
	}
}

// recheckNow makes the next request's check due, whatever the last one found:
// the route table was rebuilt, which is often what a deploy does.
func (s *staticSite) recheckNow() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checkedAt, s.again = time.Time{}, true
}

// windowLocked is how long after the last check the next one is due. The
// caller holds mu.
func (s *staticSite) windowLocked() time.Duration {
	if s.retry > 0 {
		return min(s.retry, s.recheck)
	}
	return s.recheck
}

// servedLocked is the tree being served, pinned against the sweep. The caller
// holds mu.
func (s *staticSite) servedLocked() servedTree {
	dir := s.dir(s.name)
	return servedTree{dir: dir, version: s.version, redirects: s.redirects, headers: s.headers, unpin: s.trees.pin(dir)}
}

// awaitLocked lets go of mu until rf ends, d passes or ctx ends, then takes
// it again.
func (s *staticSite) awaitLocked(ctx context.Context, rf *staticRefresh, d time.Duration) {
	if d <= 0 {
		return
	}
	s.mu.Unlock()
	defer s.mu.Lock()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-rf.done:
	case <-timer.C:
	case <-ctx.Done():
	}
}

// refreshLocked is the running refresh, or a new one (began). The caller
// holds mu.
func (s *staticSite) refreshLocked() (rf *staticRefresh, began bool) {
	if s.refresh != nil {
		return s.refresh, false
	}
	rf = &staticRefresh{started: time.Now(), done: make(chan struct{})}
	s.refresh, s.again = rf, false
	go s.runRefresh(rf)
	return rf, true
}

// runRefresh runs rf and records how it ended.
func (s *staticSite) runRefresh(rf *staticRefresh) {
	gen, genKnown := s.indexGen() // before the pointer is read: a move since then is seen again
	err := s.refreshOnce()

	s.mu.Lock()
	serving := s.version
	if gen != s.gen || genKnown != s.genKnown {
		s.retry = 0 // the failures before were of something else
	}
	s.gen, s.genKnown, s.failed = gen, genKnown, err
	if err != nil {
		s.checkedAt = time.Now() // the retry counts from here
		s.retry = max(staticRetryFirst, min(2*s.retry, staticRecheck))
	} else {
		s.checkedAt = rf.started // what was read is as old as the start
		s.retry = 0
	}
	if s.again {
		s.checkedAt = time.Time{}
	}
	s.refresh = nil
	rf.err = err
	close(rf.done)
	s.mu.Unlock()

	if err != nil && serving != "" { // ServeHTTP logs it for a site serving nothing
		log.Printf("edge: static %s/%s: %v — still serving cached %s", s.app, s.channel, err, serving)
	}
}

// refreshOnce reads the channel pointer and, when it names another release
// than the one served, downloads it and swaps to it. Only runRefresh calls
// it, one at a time, so it alone writes what is served and mu is taken only
// to swap.
func (s *staticSite) refreshOnce() (err error) {
	defer func() {
		// On a request's goroutine net/http would catch this. Here it
		// would end the edge, and every site on it, over one site's bytes.
		if p := recover(); p != nil {
			err = fmt.Errorf("refresh panicked: %v\n%s", p, debug.Stack())
		}
	}()
	// Not a request's context: the download serves everyone who comes after
	// the client that asked for it.
	ctx, cancel := context.WithTimeout(context.Background(), staticRefreshMax)
	defer cancel()

	pctx, pcancel := context.WithTimeoutCause(ctx, staticStall, errStaticStall)
	defer pcancel()
	cp, err := release.Channel(pctx, s.store, s.pub, s.acct, s.app, s.channel)
	if err != nil {
		return fmt.Errorf("resolve channel: %w", err)
	}
	if err := s.ratchet.Admit(s.acct, cp); err != nil {
		return err
	}
	want := cp.Digest
	s.mu.Lock()
	same := cp.Version == s.version && (want == "" || want == s.digest)
	s.mu.Unlock()
	if same {
		return nil
	}
	// A pointer that signs no digest (the account's marker off, the
	// default) binds nothing by itself: the bytes under the version are
	// whatever the bucket holds. So the build is bound to its signed
	// promotion record instead, as adoption binds a digestless head
	// (stagePointerHead), before anything is fetched: without a record,
	// or with a manifest that does not hash to it, nothing is extracted
	// and the cached tree, if any, keeps being served (hunt H3-M1 class,
	// fix round 1).
	if want == "" {
		want, err = release.RecordedManifestDigest(pctx, s.store, s.pub, s.acct, s.app, cp.Version)
		if err != nil {
			return fmt.Errorf("stage %s: %w", cp.Version, err)
		}
	}
	// From the check of what is on disk to the record of what is served,
	// no sweep touches this app's directory.
	defer s.trees.begin(s.appDir())()
	name, digest, err := s.ensureExtracted(ctx, cp.Version, want)
	if err != nil {
		return fmt.Errorf("stage %s: %w", cp.Version, err)
	}
	redirects, headers := s.loadRedirects(s.dir(name), cp.Version), s.loadHeaders(s.dir(name), cp.Version)
	if err := s.pointCurrent(name); err != nil {
		return fmt.Errorf("swap current -> %s: %w", name, err)
	}
	s.mu.Lock()
	s.version, s.digest, s.name = cp.Version, digest, name
	s.redirects, s.headers = redirects, headers
	s.serving.Store(&name)
	s.mu.Unlock()
	s.trees.swapped()
	return nil
}

// stallGuard ends a context when nothing has been heard for d. Each call of
// heard starts the wait again; stop ends the guard.
type stallGuard struct {
	d      time.Duration
	timer  *time.Timer
	cancel context.CancelCauseFunc
}

func withStallGuard(ctx context.Context, d time.Duration) (context.Context, *stallGuard) {
	ctx, cancel := context.WithCancelCause(ctx)
	return ctx, &stallGuard{d: d, cancel: cancel, timer: time.AfterFunc(d, func() { cancel(errStaticStall) })}
}

func (g *stallGuard) heard() { g.timer.Reset(g.d) }

func (g *stallGuard) stop() {
	g.timer.Stop()
	g.cancel(nil)
}

// guardedReader is r, telling g of every byte.
type guardedReader struct {
	r io.Reader
	g *stallGuard
}

func (r guardedReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.g.heard()
	}
	return n, err
}

// indexGen is the app's generation in the change index, false when no watch
// can vouch for one.
func (s *staticSite) indexGen() (uint64, bool) {
	if s.watch == nil {
		return 0, false
	}
	w := s.watch()
	if w == nil {
		return 0, false
	}
	scope, ok := release.ChangeScope(release.ChannelKey(s.acct, s.app, s.channel))
	if !ok {
		return 0, false
	}
	return w.Gen(scope)
}

// follow starts a refresh when the change index has moved the app since the
// last one began, and runs a failed one's retry when its wait is up. A handler
// that serves nothing yet waits to be asked, and a running refresh is left to
// finish: the next round compares again.
func (s *staticSite) follow() {
	gen, ok := s.indexGen()
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.version == "" || s.refresh != nil {
		return
	}
	if s.genKnown && s.gen == gen && (s.failed == nil || time.Since(s.checkedAt) < s.windowLocked()) {
		return
	}
	s.refreshLocked()
}

// followStaticMoves keeps every static handler in step with the change index,
// until ctx ends. A box with no change index armed has no watch, and its
// handlers keep to the recheck window alone.
func (e *Edge) followStaticMoves(ctx context.Context, every, pollAge time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		changed := e.followStaticOnce(ctx, pollAge)
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-tick.C:
		}
	}
}

// followStaticOnce is one round. The channel it returns closes at the next
// move of the index; it is nil with no watch armed.
func (e *Edge) followStaticOnce(ctx context.Context, pollAge time.Duration) <-chan struct{} {
	w := e.staticWatch()
	if w == nil {
		return nil
	}
	changed := w.Changes() // before the generations are read, so no move falls between
	pctx, cancel := context.WithTimeout(ctx, release.ChangeIndexPollTimeout)
	defer cancel()
	_ = w.PollIfOlder(pctx, pollAge) // a failed poll vouches for nothing, and follow skips
	e.staticTrees.follow()
	return changed
}

// staticWatch is the process's change-index watch, nil while none is armed.
func (e *Edge) staticWatch() *release.ChangeWatch {
	if e.changeWatch == nil {
		return nil
	}
	return e.changeWatch()
}

// follow runs each live handler's follow.
func (t *staticTrees) follow() {
	if t == nil {
		return
	}
	t.mu.Lock()
	sites := append([]weak.Pointer[staticSite](nil), t.sites...)
	t.mu.Unlock()
	for _, w := range sites {
		if s := w.Value(); s != nil {
			s.follow()
		}
	}
}
