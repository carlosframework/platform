package console

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The request memo: one page view reads each of a few remote things at most
// once, however many of its parts ask (the box reports, the edges files, the
// app's instances.json). It lives in the request's context and dies with the
// request: nothing is shared between requests, so nothing here can go stale.
//
// registerRoute installs it on GET and HEAD requests only. A write door's
// request has none, so every read a door decides on (liveEdges for
// placement, the strict box loads) is its own, made when it asks.
//
// A memoized value is shared by every reader in the request: callers treat
// these results as read-only, as they always have. A failed load is
// memoized too, so a second reader in the same request gets the same error
// rather than a second attempt. The load runs under the first reader's
// context (a part with a shorter timeout bounds it for every reader after).

type reqMemoKey struct{}

type reqMemo struct {
	mu      sync.Mutex
	entries map[string]*reqMemoEntry
}

type reqMemoEntry struct {
	done chan struct{}
	val  any
	err  error
}

// errMemoLoadPanicked is what a reader waiting on a load sees when that
// load panicked.
var errMemoLoadPanicked = errors.New("console: request memo: the load panicked")

// withReqMemo returns ctx with a fresh, empty memo.
func withReqMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, reqMemoKey{}, &reqMemo{entries: map[string]*reqMemoEntry{}})
}

// memoize is load's answer for key, made at most once per memo. With no
// memo in ctx, load runs every time. Concurrent readers of one key in one
// request wait for the first one's load.
func memoize[T any](ctx context.Context, key string, load func() (T, error)) (T, error) {
	m, _ := ctx.Value(reqMemoKey{}).(*reqMemo)
	if m == nil {
		return load()
	}
	m.mu.Lock()
	e, ok := m.entries[key]
	if !ok {
		e = &reqMemoEntry{done: make(chan struct{}), err: errMemoLoadPanicked}
		m.entries[key] = e
	}
	m.mu.Unlock()
	if ok {
		<-e.done
		v, _ := e.val.(T)
		return v, e.err
	}
	defer close(e.done)
	v, err := load()
	e.val, e.err = v, err
	return v, err
}

// memoFinished is key's value when this request's memo holds a load of it
// that has finished without error; ok is false otherwise (no memo, no
// such load, one still running, or one that failed). It never loads and
// never waits.
func memoFinished[T any](ctx context.Context, key string) (v T, ok bool) {
	m, _ := ctx.Value(reqMemoKey{}).(*reqMemo)
	if m == nil {
		return v, false
	}
	m.mu.Lock()
	e, has := m.entries[key]
	m.mu.Unlock()
	if !has {
		return v, false
	}
	select {
	case <-e.done:
	default:
		return v, false
	}
	if e.err != nil {
		return v, false
	}
	v, ok = e.val.(T)
	return v, ok
}

// withReqMemoOnViews gives each GET and HEAD request a memo of its own.
func withReqMemoOnViews(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if readOnlyMethod(r.Method) {
			r = r.WithContext(withReqMemo(r.Context()))
		}
		h(w, r)
	}
}

// loadedBoxes is one memoized read of a prefix's box reports, when it
// finished, and the page views' box-report cache generation (boxReports)
// when it began: pageBoxReports holds the read only if no invalidation
// came between.
type loadedBoxes struct {
	boxes    []status.Box
	complete bool
	at       time.Time
	gen      uint64
}

// boxesMemoKey is loadBoxes' memo key for prefix.
func boxesMemoKey(prefix string) string { return "boxes:" + prefix }

// loadBoxes is status.LoadBoxesComplete on st under prefix ("" for the
// platform's own boxes, "fleets/<name>/" for a customer fleet's), once per
// request, with the reports read concurrently (loadBoxesConcurrently).
// complete and err are exactly the load's: a partial listing stays partial
// for every reader. The memo key names only the prefix, so st is always the
// console's release store. The slice is clipped, so a reader that appends
// to it gets a copy rather than writing into the memo's.
func (s *Server) loadBoxes(ctx context.Context, st release.Store, prefix string) (boxes []status.Box, complete bool, err error) {
	l, err := memoize(ctx, boxesMemoKey(prefix), func() (loadedBoxes, error) {
		store := st
		if prefix != "" {
			store = release.NewPrefixStore(st, prefix)
		}
		gen := s.boxReports.generation()
		b, c, err := loadBoxesConcurrently(ctx, store)
		return loadedBoxes{b, c, time.Now(), gen}, err
	})
	return l.boxes[:len(l.boxes):len(l.boxes)], l.complete, err
}

// liveEdges is the one read every automatic-eligibility caller makes: the
// edges files joined with box liveness as of now (F1), once per request.
func (s *Server) liveEdges(ctx context.Context) (edgesSnapshot, error) {
	return memoize(ctx, "edges", func() (edgesSnapshot, error) {
		return readLiveEdgesSnapshot(ctx, s.cfg.Releases, time.Now())
	})
}

// instancesManifest is the app's instances.json (provision.GetManifest),
// once per request.
func (s *Server) instancesManifest(ctx context.Context, sqid, app string) (*provision.Manifest, error) {
	return memoize(ctx, "instances-manifest:"+sqid+"/"+app, func() (*provision.Manifest, error) {
		return provision.GetManifest(ctx, s.cfg.Releases, sqid, app)
	})
}
