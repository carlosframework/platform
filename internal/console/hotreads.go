package console

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// Concurrent reads for the slow GET routes (console-perf-hot-routes): the
// CLI's instance list and system status, the account home, and the
// operator's dashboard and Boxes. Each helper here makes the requests the
// sequential code it replaces made, and gives the same answer in the same
// order; only the waiting overlaps. Nothing is kept between requests.

// readConcurrency bounds how many requests one fan-out has in flight. It
// matches the AWS SDK's idle connections per host (10), so a fan-out reuses
// warm connections rather than opening new ones.
const readConcurrency = 10

// runConcurrently runs every fn at once and returns when all have. A panic
// in one is raised again on the caller's goroutine once all have returned,
// so it reaches the request's own recovery as it did when the calls ran in
// sequence.
func runConcurrently(fns ...func()) {
	forEachLimit(len(fns), len(fns), func(i int) { fns[i]() })
}

// forEachLimit runs fn(i) for every i in [0, n), at most limit at a time,
// and returns when all have. A panic is raised again as in runConcurrently.
func forEachLimit(n, limit int, fn func(i int)) {
	if n <= 0 {
		return
	}
	if n == 1 {
		fn(0)
		return
	}
	limit = max(1, min(limit, n))
	var (
		next     atomic.Int64
		wg       sync.WaitGroup
		panicked atomic.Pointer[any]
	)
	for range limit {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if v := recover(); v != nil {
					panicked.CompareAndSwap(nil, &v)
				}
			}()
			for {
				i := int(next.Add(1) - 1)
				if i >= n {
					return
				}
				fn(i)
			}
		}()
	}
	wg.Wait()
	if v := panicked.Load(); v != nil {
		panic(*v)
	}
}

// errNoListMod is a prefetchStore's ListMod answer over a store that cannot
// list modification times: the reader then falls back to List, as it does
// when the store is not a release.ModLister at all.
var errNoListMod = errors.New("console: the store cannot list modification times")

// prefetchStore lets a reader whose reads follow from its listings alone
// read concurrently without being rewritten. readConcurrently runs the
// reader twice over it. The first pass is dry: its listings go to the
// store and are kept, and each Get is noted and answered with dryBody,
// which the reader accepts without a word. The second pass is the real
// one: it gets the kept listings, and the noted keys are fetched ahead of
// it, in the order the dry pass asked for them, while it runs. So it
// decides on exactly the bytes it would have read itself. The reader keeps
// every rule of its own (which keys it reads, its caps, how it judges a
// body), so nothing is copied out of it.
//
// The bytes held are bounded, not only the requests: a fetched body holds
// one of readConcurrency window slots until the real pass takes it, so at
// most readConcurrency bodies are in flight or waiting at once. And no body
// is read past limit(key)+1 bytes, the same cap the reader applies (a body
// over it is cut there, still over the cap, and the reader refuses it as
// it always did), so a box that writes huge reports costs the console at
// most readConcurrency times the cap, however many it writes.
type prefetchStore struct {
	release.Store
	dryBody []byte
	// dryFor, when set, answers the dry pass per key instead of dryBody:
	// for a reader that accepts a body silently only under its own key.
	dryFor func(key string) []byte
	// limit is the most bytes the reader accepts for key, 0 for no limit.
	limit func(key string) int64

	mu      sync.Mutex
	dry     bool
	lists   map[string]listed
	dirs    map[string]listed
	mods    map[string]listedMod
	asked   []string
	pending map[string]*pendingGet
	window  chan struct{}
	// held is the bytes fetched and not yet taken; stats its most, and the
	// largest body, for the tests.
	held  int64
	stats prefetchStats
}

// prefetchStats is what one concurrent read held: the most fetched bytes
// at once, and the largest single body.
type prefetchStats struct {
	Peak, Largest int64
}

type listed struct {
	keys []string
	err  error
}

type listedMod struct {
	mods []release.KeyMod
	err  error
}

type fetched struct {
	body []byte
	etag string
	err  error
}

// pendingGet is one key the dry pass named: whether its fetch has started,
// whether the real pass has asked for it, and the fetch's result once done
// is closed.
type pendingGet struct {
	started, taken bool
	done           chan struct{}
	f              fetched
}

func (p *prefetchStore) List(ctx context.Context, prefix string) ([]string, error) {
	p.mu.Lock()
	l, ok := p.lists[prefix]
	p.mu.Unlock()
	if !ok {
		keys, err := p.Store.List(ctx, prefix)
		l = listed{keys: keys, err: err}
		p.mu.Lock()
		p.lists[prefix] = l
		p.mu.Unlock()
	}
	return slices.Clone(l.keys), l.err
}

// ListDirs is List's twin for a reader that discovers its keys a level at
// a time (the economics sweep's boxes): each prefix is listed once, by the
// dry pass, and the real pass gets the same answer.
func (p *prefetchStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	p.mu.Lock()
	l, ok := p.dirs[prefix]
	p.mu.Unlock()
	if !ok {
		dirs, err := p.Store.ListDirs(ctx, prefix)
		l = listed{keys: dirs, err: err}
		p.mu.Lock()
		p.dirs[prefix] = l
		p.mu.Unlock()
	}
	return slices.Clone(l.keys), l.err
}

func (p *prefetchStore) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	p.mu.Lock()
	l, ok := p.mods[prefix]
	p.mu.Unlock()
	if !ok {
		if ml, can := p.Store.(release.ModLister); can {
			mods, err := ml.ListMod(ctx, prefix)
			l = listedMod{mods: mods, err: err}
		} else {
			l = listedMod{err: errNoListMod}
		}
		p.mu.Lock()
		p.mods[prefix] = l
		p.mu.Unlock()
	}
	return slices.Clone(l.mods), l.err
}

func (p *prefetchStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	p.mu.Lock()
	if p.dry {
		p.asked = append(p.asked, key)
		p.mu.Unlock()
		if p.dryFor != nil {
			return p.dryFor(key), "", nil
		}
		return slices.Clone(p.dryBody), "", nil
	}
	pg, ok := p.pending[key]
	if !ok || pg.taken {
		p.mu.Unlock()
		f := p.readOne(ctx, key)
		return f.body, f.etag, f.err
	}
	pg.taken = true
	started := pg.started
	p.mu.Unlock()
	if !started {
		// Asked before its turn: read it here (the fetcher skips it).
		f := p.readOne(ctx, key)
		return f.body, f.etag, f.err
	}
	<-pg.done
	p.mu.Lock()
	p.held -= int64(len(pg.f.body))
	f := pg.f
	pg.f = fetched{}
	p.mu.Unlock()
	<-p.window
	return f.body, f.etag, f.err
}

// readOne reads key from the store, no further than its limit and one
// byte: a body over the limit comes back cut at limit+1 bytes, which the
// reader refuses as over its cap without the rest ever being held.
func (p *prefetchStore) readOne(ctx context.Context, key string) fetched {
	rc, etag, err := release.OpenObject(ctx, p.Store, key)
	if errors.Is(err, errors.ErrUnsupported) {
		body, etag, err := p.Store.Get(ctx, key)
		return fetched{body: body, etag: etag, err: err}
	}
	if err != nil {
		return fetched{err: err}
	}
	defer rc.Close()
	var r io.Reader = rc
	if n := p.limitOf(key); n > 0 {
		r = io.LimitReader(rc, n+1)
	}
	body, err := io.ReadAll(r)
	if err != nil {
		return fetched{err: err}
	}
	return fetched{body: body, etag: etag}
}

func (p *prefetchStore) limitOf(key string) int64 {
	if p.limit == nil {
		return 0
	}
	return p.limit(key)
}

// fetchAhead fetches keys in order, each into its pendingGet, holding a
// window slot from the start of a fetch until the real pass takes the
// body. It returns when stop is closed or every key has been started, and
// done is closed once every fetch it started has finished.
func (p *prefetchStore) fetchAhead(ctx context.Context, keys []string, stop <-chan struct{}, done chan<- struct{}, panicked *atomic.Pointer[any]) {
	var wg sync.WaitGroup
	defer func() {
		wg.Wait()
		close(done)
	}()
	for _, k := range keys {
		select {
		case p.window <- struct{}{}:
		case <-stop:
			return
		}
		p.mu.Lock()
		pg := p.pending[k]
		if pg.taken {
			p.mu.Unlock()
			<-p.window
			continue
		}
		pg.started = true
		p.mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(pg.done)
			defer func() {
				if v := recover(); v != nil {
					panicked.CompareAndSwap(nil, &v)
					pg.f = fetched{err: errMemoLoadPanicked}
				}
			}()
			f := p.readOne(ctx, k)
			p.mu.Lock()
			pg.f = f
			p.held += int64(len(f.body))
			p.stats.Peak = max(p.stats.Peak, p.held)
			p.stats.Largest = max(p.stats.Largest, int64(len(f.body)))
			p.mu.Unlock()
		}()
	}
}

// readConcurrently is read(st), with the object reads read makes after its
// listings made concurrently (prefetchStore), no body read past limit(key)
// and one byte (limit nil, or 0 for a key, is no limit). read must decide
// which keys to Get from its listings alone, never from a body it read,
// and must take dryBody as a body it accepts silently; a key it asks for
// in the real pass that the dry pass did not name is read when asked.
func readConcurrently[T any](ctx context.Context, st release.Store, dryBody []byte, limit func(key string) int64, read func(release.Store) T) T {
	out, _ := readConcurrentlyStats(ctx, st, dryBody, limit, read)
	return out
}

// readConcurrentlyStats is readConcurrently, and what it held.
func readConcurrentlyStats[T any](ctx context.Context, st release.Store, dryBody []byte, limit func(key string) int64, read func(release.Store) T) (T, prefetchStats) {
	return readConcurrentlyStatsFor(ctx, st, dryBody, nil, limit, read)
}

// readConcurrentlyStatsFor is readConcurrentlyStats with the dry pass's
// body chosen per key by dryFor when it is set.
func readConcurrentlyStatsFor[T any](ctx context.Context, st release.Store, dryBody []byte, dryFor func(key string) []byte, limit func(key string) int64, read func(release.Store) T) (T, prefetchStats) {
	p := &prefetchStore{Store: st, dryBody: dryBody, dryFor: dryFor, limit: limit, dry: true,
		lists: map[string]listed{}, dirs: map[string]listed{}, mods: map[string]listedMod{}, pending: map[string]*pendingGet{},
		window: make(chan struct{}, readConcurrency)}
	read(p)
	p.mu.Lock()
	p.dry = false
	var keys []string
	for _, k := range p.asked {
		if _, seen := p.pending[k]; !seen {
			p.pending[k] = &pendingGet{done: make(chan struct{})}
			keys = append(keys, k)
		}
	}
	p.mu.Unlock()
	stop, fetchDone := make(chan struct{}), make(chan struct{})
	var panicked atomic.Pointer[any]
	go p.fetchAhead(ctx, keys, stop, fetchDone, &panicked)
	out := func() T {
		defer func() {
			// Start nothing more, and wait for every fetch started, so
			// nothing this read began outlives it.
			close(stop)
			<-fetchDone
		}()
		return read(p)
	}()
	if v := panicked.Load(); v != nil {
		panic(*v)
	}
	p.mu.Lock()
	stats := p.stats
	p.mu.Unlock()
	return out, stats
}

// boxReportCap is the largest box report status.LoadBoxesComplete accepts
// (status's maxFleetBoxBodyBytes): a customer fleet's boxes write their own
// reports, so a prefetch reads none of them past it and one byte.
// TestBoxReportCapIsStatusCap holds the two equal.
const boxReportCap = 1 << 20

// boxReportLimit limits every key a box-report load reads to boxReportCap.
func boxReportLimit(string) int64 { return boxReportCap }

// boxReportKeyLimit limits only the box reports among a reader's keys, for
// a reader that also reads other objects (the edge-address fold).
func boxReportKeyLimit(key string) int64 {
	if strings.HasPrefix(key, "status/boxes/") {
		return boxReportCap
	}
	return 0
}

// loadBoxesConcurrently is status.LoadBoxesComplete on st with the box
// reports read concurrently: the same listing, the same reports, the same
// skips and the same completeness. "{}" decodes to an empty report, which
// LoadBoxesComplete keeps without logging.
func loadBoxesConcurrently(ctx context.Context, st release.Store) ([]status.Box, bool, error) {
	return loadBoxesBounded(ctx, st, false)
}

// loadBoxesUnaged is loadBoxesConcurrently without the status listing's
// one-day horizon: every report listed is read, however long ago it was
// written (the resolved-latest floor, hunt H3-M9). Only the listing changes.
// unagedStore wraps the prefetch store inside the read, so the horizon's
// ListMod is hidden from status alone, while every body is still read by
// the prefetch through the real store's Open, cut at boxReportCap and one
// byte (round 2: wrapping the real store instead would hide its Open too,
// and OpenObject would fall back to a whole-object Get).
func loadBoxesUnaged(ctx context.Context, st release.Store) ([]status.Box, bool, error) {
	return loadBoxesBounded(ctx, st, true)
}

func loadBoxesBounded(ctx context.Context, st release.Store, unaged bool) ([]status.Box, bool, error) {
	type out struct {
		boxes    []status.Box
		complete bool
		err      error
	}
	o := readConcurrently(ctx, st, []byte("{}"), boxReportLimit, func(s release.Store) out {
		if unaged {
			s = unagedStore{s}
		}
		b, c, err := status.LoadBoxesComplete(ctx, s)
		return out{b, c, err}
	})
	return o.boxes, o.complete, o.err
}

// unagedStore hides a store's ListMod, so status.LoadBoxesComplete lists
// every report rather than only those written in the last day (status's
// statusListingHorizon, which lists whole a store that is not a
// release.ModLister). It hides every other optional method too, Open among
// them, so it wraps only the prefetch store, whose Get is the bounded read
// (loadBoxesUnaged); never a store whose Get reads whole objects.
type unagedStore struct{ release.Store }

// readEdgesSnapshotConcurrently is readEdgesSnapshot with the edges files
// read concurrently: the same listing, files and skips. The dry body is
// the smallest versioned edges file naming the box its key names, which
// the snapshot keeps without logging (it skips, and logs, a body naming
// another box: hunt H3-M4).
func readEdgesSnapshotConcurrently(ctx context.Context, st release.Store) (edgesSnapshot, error) {
	type out struct {
		snap edgesSnapshot
		err  error
	}
	o, _ := readConcurrentlyStatsFor(ctx, st, nil, edgesDryBody, nil, func(s release.Store) out {
		snap, err := readEdgesSnapshot(ctx, s)
		return out{snap, err}
	})
	return o.snap, o.err
}

// edgesDryBody is the smallest versioned edges file for key's box.
func edgesDryBody(key string) []byte {
	box, ok := edgesfile.BoxFromKey(key)
	if !ok {
		box = "-"
	}
	raw, _ := json.Marshal(map[string]any{"v": 1, "box": box})
	return raw
}
