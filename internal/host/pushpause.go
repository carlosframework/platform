package host

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/pushsubmit"
	"github.com/carlosframework/platform/internal/release"
)

// pushPauseReadTimeout bounds one read of an app's pause record.
const pushPauseReadTimeout = 2 * time.Second

// pushPauseRetryErr is how long after a failed read the next Paused asks
// the store again (on its own goroutine).
const pushPauseRetryErr = 30 * time.Second

// pushPauseCache is the agent's copy of each app's push pause (platform
// push submission design, decision 6): apps/<acct>/<app>/push/pause.json,
// written by the console's operator door, which bumps the serial. It is
// read on an app's first push, bounded, and re-read for every cached app
// on each serial move (Refresh, from fastTick), so a pause normally
// reaches the verb within seconds.
//
// Its limits, as the design states them: a read that fails keeps the last
// value read (and is retried, on its own goroutine, no sooner than
// pushPauseRetryErr later); an app never read successfully (the agent just
// started, the store unreachable) is not paused, logged once per app; and
// a compromised agent ignores it. An absent record is not paused.
type pushPauseCache struct {
	// base is the agent's context: every read is bounded below it, and a
	// push's own request context is never used, so a read one push
	// started is not cut off when that push's caller goes away.
	base     context.Context
	open     func(context.Context) (release.Store, error)
	openMu   sync.Mutex
	openedAt time.Time
	store    release.Store
	now      func() time.Time
	logf     func(string, ...any)

	mu       sync.Mutex
	entries  map[pushPauseKey]pushPauseEntry
	unread   map[pushPauseKey]bool // logged as never read
	retrying map[pushPauseKey]bool

	refreshing atomic.Bool
}

type pushPauseKey struct{ acct, app string }

type pushPauseEntry struct {
	paused bool
	known  bool      // some read has succeeded
	ok     bool      // the last read succeeded
	at     time.Time // of the last read
	etag   string
}

// pushPauseReopenEvery is the least time between two attempts to open the
// deploy store.
const pushPauseReopenEvery = time.Minute

func newPushPauseCache(base context.Context, s release.Store) *pushPauseCache {
	return &pushPauseCache{base: base, store: s, now: time.Now, logf: log.Printf,
		entries: map[pushPauseKey]pushPauseEntry{}, unread: map[pushPauseKey]bool{}, retrying: map[pushPauseKey]bool{}}
}

// newPushPauseCacheOpening is a cache that opens its store itself, now and
// again on later use until it succeeds.
func newPushPauseCacheOpening(base context.Context, open func(context.Context) (release.Store, error)) *pushPauseCache {
	c := newPushPauseCache(base, nil)
	c.open = open
	c.storeNow()
	return c
}

func (c *pushPauseCache) storeNow() release.Store {
	c.openMu.Lock()
	defer c.openMu.Unlock()
	if c.store != nil || c.open == nil {
		return c.store
	}
	now := c.now()
	if !c.openedAt.IsZero() && now.Sub(c.openedAt) < pushPauseReopenEvery {
		return nil
	}
	c.openedAt = now
	ctx, cancel := context.WithTimeout(c.base, pushPauseReadTimeout)
	defer cancel()
	s, err := c.open(ctx)
	if err != nil {
		c.logf("agent: ERROR: push pause: no deploy store (%v); an app whose pause was never read is not paused, retried every %v", err, pushPauseReopenEvery)
		return nil
	}
	c.store = s
	return s
}

// armedPushPause is the agent's cache, for the serial-move refresh in
// fastTick. Nil until wireSubmission arms one.
var armedPushPause atomic.Pointer[pushPauseCache]

// Paused reports whether an operator paused the app's push. A cached
// answer is used as it is; the first ask for an app reads its record,
// bounded. A cached answer whose last read failed is still used, and is
// read again on its own goroutine once pushPauseRetryErr has passed.
func (c *pushPauseCache) Paused(acct, app string) bool {
	if c == nil {
		return false
	}
	k := pushPauseKey{acct, app}
	c.mu.Lock()
	e, ok := c.entries[k]
	retry := ok && !e.ok && c.now().Sub(e.at) >= pushPauseRetryErr && !c.retrying[k]
	if retry {
		c.retrying[k] = true
	}
	c.mu.Unlock()
	if retry {
		go func() {
			ctx, cancel := context.WithTimeout(c.base, pushPauseReadTimeout)
			defer cancel()
			c.read(ctx, k)
			c.mu.Lock()
			delete(c.retrying, k)
			c.mu.Unlock()
		}()
	}
	if !ok {
		ctx, cancel := context.WithTimeout(c.base, pushPauseReadTimeout)
		defer cancel()
		e = c.read(ctx, k)
	}
	if !e.known {
		c.mu.Lock()
		first := !c.unread[k]
		c.unread[k] = true
		c.mu.Unlock()
		if first {
			c.logf("agent: push pause of %s/%s could not be read; it is treated as not paused until a read succeeds", acct, app)
		}
		return false
	}
	return e.paused
}

// Refresh re-reads every cached app. fastTick runs it on each serial move,
// on its own goroutine; a refresh still running when the next move comes
// is not doubled.
func (c *pushPauseCache) Refresh(ctx context.Context) {
	if c == nil || !c.refreshing.CompareAndSwap(false, true) {
		return
	}
	defer c.refreshing.Store(false)
	c.mu.Lock()
	keys := make([]pushPauseKey, 0, len(c.entries))
	for k := range c.entries {
		keys = append(keys, k)
	}
	c.mu.Unlock()
	for _, k := range keys {
		rctx, cancel := context.WithTimeout(ctx, pushPauseReadTimeout)
		c.read(rctx, k)
		cancel()
	}
}

// read fetches and stores one app's pause, and returns the entry. A read
// that fails, or a body that does not decode, keeps the last value read.
func (c *pushPauseCache) read(ctx context.Context, k pushPauseKey) pushPauseEntry {
	c.mu.Lock()
	prev := c.entries[k]
	c.mu.Unlock()
	var (
		body []byte
		etag string
		err  = errors.New("no deploy store")
	)
	if s := c.storeNow(); s != nil {
		body, etag, err = s.Get(ctx, pushsubmit.PauseKey(k.acct, k.app))
	}
	now := c.now()
	e := pushPauseEntry{at: now}
	switch {
	case errors.Is(err, os.ErrNotExist):
		e.known, e.ok = true, true
	case err != nil:
		e.paused, e.known = prev.paused, prev.known
		c.failed(k, prev, err)
	case prev.known && etag != "" && etag == prev.etag:
		e.paused, e.known, e.ok, e.etag = prev.paused, true, true, etag
	default:
		var p pushsubmit.Pause
		if derr := json.Unmarshal(body, &p); derr != nil {
			e.paused, e.known = prev.paused, prev.known
			c.failed(k, prev, derr)
			break
		}
		e.paused, e.known, e.ok, e.etag = p.Paused, true, true, etag
	}
	c.mu.Lock()
	c.entries[k] = e
	c.mu.Unlock()
	return e
}

// failed logs a failed read when the last read had succeeded (or there
// was none), so a store that stays down is one line, not one a push.
func (c *pushPauseCache) failed(k pushPauseKey, prev pushPauseEntry, err error) {
	if prev.at.IsZero() || prev.ok {
		c.logf("agent: push pause of %s/%s unreadable: %v (the last value read stands: paused=%v)", k.acct, k.app, err, prev.known && prev.paused)
	}
}
