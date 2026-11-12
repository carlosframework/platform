package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The request memo: one page view reads each of a few remote things at most
// once, however many of its parts ask (the box reports, the edges files, the
// app's instances.json). It lives in the request's context and dies with the
// request: nothing is shared between requests, so nothing here can go stale.
//
// registerRoute installs it on GET and HEAD requests. A write door's
// request gets a narrower one (withWriteMemo): live edges, box reports, and
// the platform pointer used for stateless admission. A selection mutation
// does not write those objects. Every other
// read a door decides on (a record, a manifest, a pointer) is still its own,
// made when it asks: a door may write the very object it read a moment ago.
// Before console-slow-writes a write door had no memo at all, and one
// instance create read the edges files three times and the box reports
// twice.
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
	// only, when set, is the keys this memo holds: any other key loads
	// every time, as with no memo (withWriteMemo).
	only func(key string) bool
}

type reqMemoEntry struct {
	done chan struct{}
	val  any
	err  error
	// panicked and panicVal are set when the load panicked: every reader
	// waiting on it panics with the same value, as the loader did, so a
	// panic is never a failed read that a caller could answer as "none".
	panicked bool
	panicVal any
}

// errMemoLoadPanicked is a panicked load's memoized error, for readers
// that look without waiting (memoFinished).
var errMemoLoadPanicked = errors.New("console: request memo: the load panicked")

// withReqMemo returns ctx with a fresh, empty memo.
func withReqMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, reqMemoKey{}, &reqMemo{entries: map[string]*reqMemoEntry{}})
}

// withWriteMemo returns ctx with a fresh, empty memo that holds only the
// keys writeMemoKey names.
func withWriteMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, reqMemoKey{}, &reqMemo{entries: map[string]*reqMemoEntry{}, only: writeMemoKey})
}

// writeMemoKey includes the stateless platform-floor snapshot so a preflight
// and the guarded selection share one read, including a failed read.
func writeMemoKey(key string) bool {
	return strings.HasPrefix(key, "copies-config:") || key == "edges" || strings.HasPrefix(key, "boxes:") || strings.HasPrefix(key, "stateless-system-pointer:") || strings.HasPrefix(key, "stateless-manifest:")
}

// withoutReqMemo is ctx with no request memo: every read under it goes to
// the store. A binding judgment uses it (replicaFloorJudge), so a value
// written after the request's earlier read is seen.
func withoutReqMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, reqMemoKey{}, (*reqMemo)(nil))
}

// memoOf is ctx's memo when it holds key, nil otherwise.
func memoOf(ctx context.Context, key string) *reqMemo {
	m, _ := ctx.Value(reqMemoKey{}).(*reqMemo)
	if m == nil || (m.only != nil && !m.only(key)) {
		return nil
	}
	return m
}

// memoize is load's answer for key, made at most once per memo. With no
// memo in ctx, or one that does not hold key, load runs every time.
// Concurrent readers of one key in one request wait for the first one's
// load, each for no longer than its own ctx allows: a reader whose ctx
// ends first gets ctx's error, and the load carries on for the others.
// When the load panics, the loader and every reader waiting on it panic
// with the same value. Every goroutine that calls memoize could have been
// the loader, so each already answers a panic from it.
func memoize[T any](ctx context.Context, key string, load func() (T, error)) (T, error) {
	m := memoOf(ctx, key)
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
		select {
		case <-e.done:
		case <-ctx.Done():
			var zero T
			return zero, ctx.Err()
		}
		if e.panicked {
			panic(e.panicVal)
		}
		v, _ := e.val.(T)
		return v, e.err
	}
	defer close(e.done)
	defer func() {
		if v := recover(); v != nil {
			e.panicked, e.panicVal = true, v
			panic(v)
		}
	}()
	v, err := load()
	e.val, e.err = v, err
	return v, err
}

// memoFinished is key's value when this request's memo holds a load of it
// that has finished without error; ok is false otherwise (no memo, no
// such load, one still running, or one that failed). It never loads and
// never waits.
func memoFinished[T any](ctx context.Context, key string) (v T, ok bool) {
	m := memoOf(ctx, key)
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

// withReqMemoOnViews gives each GET and HEAD request a memo of its own,
// and every other request a write door's (withWriteMemo).
func withReqMemoOnViews(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if readOnlyMethod(r.Method) {
			r = r.WithContext(withReqMemo(r.Context()))
		} else {
			r = r.WithContext(withWriteMemo(r.Context()))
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

// errLiveEdgesNoBucket is liveEdges' answer on a console with no
// deployment bucket.
var errLiveEdgesNoBucket = errors.New("console: no deployment bucket, so no edges to read")

// liveEdges is the one read every automatic-eligibility caller makes: the
// edges files joined with box liveness as of now (F1), once per request.
// The edges files and the box reports are read at once, each fan-out
// concurrent (readEdgesSnapshotConcurrently, loadBoxes), and joined by
// edgesfile.JoinLive: the reads and the answer are readLiveEdgesSnapshot's
// (console-slow-writes). Only the box reports are read when the edges
// files would not list, as that read made them after; the answer is still
// the listing's error.
//
// A console with no deployment bucket has no edges files to read: the
// answer is errLiveEdgesNoBucket, which every caller treats as unread (#720).
func (s *Server) liveEdges(ctx context.Context) (edgesSnapshot, error) {
	if s.cfg.Releases == nil {
		return edgesSnapshot{}, errLiveEdgesNoBucket
	}
	return memoize(ctx, "edges", func() (edgesSnapshot, error) {
		now := time.Now()
		var (
			snap     edgesSnapshot
			snapErr  error
			boxes    []status.Box
			complete bool
			boxesErr error
		)
		runConcurrently(
			func() { snap, snapErr = readEdgesSnapshotConcurrently(ctx, s.cfg.Releases) },
			func() { boxes, complete, boxesErr = s.loadBoxes(ctx, s.cfg.Releases, "") },
		)
		if snapErr != nil {
			return snap, snapErr
		}
		return edgesfile.JoinLive(snap, boxes, complete, boxesErr, now), nil
	})
}

// instancesManifest is the app's instances.json (provision.GetManifest),
// once per request.
func (s *Server) instancesManifest(ctx context.Context, sqid, app string) (*provision.Manifest, error) {
	return memoize(ctx, "instances-manifest:"+sqid+"/"+app, func() (*provision.Manifest, error) {
		return provision.GetManifest(ctx, s.cfg.Releases, sqid, app)
	})
}

// prefetchLiveEdges starts the request's liveEdges read in the background,
// for a door that will ask for it later and has independent work to do
// first (console-slow-writes): the answer lands in the request's memo,
// where the later ask finds it, or waits for it. With no memo holding the
// snapshot it does nothing, since a read nobody could find would be
// wasted. ctx bounds the read: pass the door's own deadline, so a stalled
// read ends when the door's work would. The returned stop cancels the read
// if it is still running and waits for it, so nothing the prefetch began
// outlives the handler: call it before returning. A panic in the read is
// logged here and kept in the memo, and the later ask panics with it in
// the handler, as it did when the handler made the read itself: a panic
// never becomes a failed read that a gate could answer as "no files".
func (s *Server) prefetchLiveEdges(ctx context.Context) (stop func()) {
	if s.cfg.Releases == nil || memoOf(ctx, "edges") == nil {
		return func() {}
	}
	pctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if v := recover(); v != nil {
				log.Printf("console: prefetch of the live edges snapshot panicked: %v", v)
			}
		}()
		_, _ = s.liveEdges(pctx)
	}()
	return func() {
		cancel()
		<-done
	}
}
