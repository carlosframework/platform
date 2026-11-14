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

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/release"
)

// mailSwitchReadTimeout bounds one read of an app sender record.
const mailSwitchReadTimeout = 2 * time.Second

// mailSwitchRetryErr is how long an answer the agent could not read is
// kept before the next State asks the store again.
const mailSwitchRetryErr = 30 * time.Second

// mailSwitchLogEvery is the least time between two logged read failures
// for one app.
const mailSwitchLogEvery = time.Minute

// mailSwitchCache is the agent's copy of each app's submission switch
// (platform mail submission design, decision 10; plan "where the agent
// reads the switch"): the app sender record's submission block,
// apps/<acct>/<app>/email/senders/app.json, read on first use and re-read
// on every serial bump. The console's switch door bumps the serial, so a
// flip reaches the next spawn within seconds. The activator asks State when
// it composes CARLOS_MAIL (agentOwnedVars).
//
// A serial move marks every answer stale (MarkStale) before the move's
// passes and its restart leg run, and State reads a stale answer again,
// bounded, rather than return it (Fable's final review, P2-1, ruled
// 2026-11-14). The restart that completes a flip bounces instances at once,
// before Refresh has reached their app, and a request that woke one of them
// used to spawn it on the answer from before the flip.
//
// An answer the agent cannot read is unknown, never off (P2-2): the
// activator decides it from the instance's own bundle.
type mailSwitchCache struct {
	// open opens the deploy store; a cache built with one keeps trying it,
	// at most once a mailSwitchReopenEvery, until it succeeds (review
	// round 1, Task 4 P3: a store that failed to open at agent start used
	// to leave every app unswitched for the agent's life).
	open     func(context.Context) (release.Store, error)
	openMu   sync.Mutex
	openedAt time.Time // the last attempt
	store    release.Store
	now      func() time.Time
	logf     func(string, ...any)

	mu      sync.Mutex
	gen     uint64 // bumped by MarkStale; an entry read in an older one is stale
	entries map[mailSwitchKey]mailSwitchEntry
	logged  map[mailSwitchKey]time.Time

	refreshing atomic.Bool
}

type mailSwitchKey struct{ acct, app string }

type mailSwitchEntry struct {
	on    bool
	known bool // the read succeeded; false: it failed, and the answer is unknown
	etag  string
	at    time.Time
	gen   uint64 // the cache's gen when the read began
}

// state is the entry's answer.
func (e mailSwitchEntry) state() activator.MailSwitchState {
	switch {
	case !e.known:
		return activator.MailSwitchUnknown
	case e.on:
		return activator.MailSwitchOn
	}
	return activator.MailSwitchOff
}

func newMailSwitchCache(s release.Store) *mailSwitchCache {
	return &mailSwitchCache{store: s, now: time.Now, logf: log.Printf,
		entries: map[mailSwitchKey]mailSwitchEntry{}, logged: map[mailSwitchKey]time.Time{}}
}

// mailSwitchReopenEvery is the least time between two attempts to open the
// deploy store.
const mailSwitchReopenEvery = time.Minute

// newMailSwitchCacheOpening is a cache that opens its store itself, now and
// again on later use until it succeeds. Until then every app reads as
// unknown, and each failed attempt is logged at error level.
func newMailSwitchCacheOpening(open func(context.Context) (release.Store, error)) *mailSwitchCache {
	c := newMailSwitchCache(nil)
	c.open = open
	c.storeNow()
	return c
}

// storeNow is the cache's store, opening it if it has none and the last
// attempt is old enough.
func (c *mailSwitchCache) storeNow() release.Store {
	c.openMu.Lock()
	defer c.openMu.Unlock()
	if c.store != nil || c.open == nil {
		return c.store
	}
	now := c.now()
	if !c.openedAt.IsZero() && now.Sub(c.openedAt) < mailSwitchReopenEvery {
		return nil
	}
	c.openedAt = now
	ctx, cancel := context.WithTimeout(context.Background(), mailSwitchReadTimeout)
	defer cancel()
	s, err := c.open(ctx)
	if err != nil {
		c.logf("agent: ERROR: mail switch: no deploy store (%v); every app's switch is unknown until it opens (each instance's bundle decides its channel), retried every %v", err, mailSwitchReopenEvery)
		return nil
	}
	c.store = s
	return s
}

// armedMailSwitch is the agent's cache, for the serial-bump refresh in
// fastTick. Nil until runAgent arms one.
var armedMailSwitch atomic.Pointer[mailSwitchCache]

// State reports whether the app is switched: on, off, or unknown. A cached
// answer read since the last serial move is used; on a miss, on a stale
// answer (one read before the last MarkStale), or on an answer whose read
// failed more than mailSwitchRetryErr ago, the record is read once,
// bounded. A read that fails is unknown, whatever was cached before it, and
// logged at most once a minute per app: an answer from before a serial move
// may be the very one the move changed. The activator decides an unknown
// switch from the instance's own bundle, so a store blip neither leaves a
// switched app with no channel nor gives an unswitched one a dead one.
func (c *mailSwitchCache) State(acct, app string) activator.MailSwitchState {
	if c == nil || c.storeNow() == nil {
		return activator.MailSwitchUnknown
	}
	k := mailSwitchKey{acct, app}
	c.mu.Lock()
	e, ok := c.entries[k]
	fresh := ok && e.gen == c.gen
	c.mu.Unlock()
	if fresh && (e.known || c.now().Sub(e.at) < mailSwitchRetryErr) {
		return e.state()
	}
	ctx, cancel := context.WithTimeout(context.Background(), mailSwitchReadTimeout)
	defer cancel()
	return c.read(ctx, k).state()
}

// MarkStale makes every cached answer stale at once: the next State of
// each app reads its record again. fastTick calls it on a serial move,
// synchronously, before the move's pass set and restart leg, so no
// instance the move restarts (or a request wakes) spawns on an answer from
// before the move. A read already in flight when it is called stores a
// stale answer too.
func (c *mailSwitchCache) MarkStale() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.gen++
	c.mu.Unlock()
}

// Refresh re-reads every cached app. fastTick runs it on each serial move,
// on its own goroutine; a refresh still running when the next move comes
// is not doubled.
func (c *mailSwitchCache) Refresh(ctx context.Context) {
	if c == nil || c.storeNow() == nil || !c.refreshing.CompareAndSwap(false, true) {
		return
	}
	defer c.refreshing.Store(false)
	c.mu.Lock()
	keys := make([]mailSwitchKey, 0, len(c.entries))
	for k := range c.entries {
		keys = append(keys, k)
	}
	c.mu.Unlock()
	for _, k := range keys {
		rctx, cancel := context.WithTimeout(ctx, mailSwitchReadTimeout)
		c.read(rctx, k)
		cancel()
	}
}

// read fetches and stores one app's switch, and returns what it read. An
// absent record is off. A failed read or an undecodable body is unknown,
// so State asks again after mailSwitchRetryErr. The entry carries the
// cache's gen from before the Get, so a read that a MarkStale overtook
// stores a stale answer; and it never replaces an entry read in a later
// gen.
func (c *mailSwitchCache) read(ctx context.Context, k mailSwitchKey) mailSwitchEntry {
	c.mu.Lock()
	gen := c.gen
	prev, had := c.entries[k]
	c.mu.Unlock()
	body, etag, err := c.storeNow().Get(ctx, mailwire.SenderKey(k.acct, k.app, mailwire.SenderAppID))
	now := c.now()
	var e mailSwitchEntry
	switch {
	case errors.Is(err, os.ErrNotExist):
		e = mailSwitchEntry{on: false, known: true, at: now}
	case err != nil:
		e = c.failed(k, now, err)
	case had && prev.known && etag != "" && prev.etag == etag:
		e = mailSwitchEntry{on: prev.on, known: true, etag: etag, at: now}
	default:
		var v mailwire.SenderView
		if derr := json.Unmarshal(body, &v); derr != nil {
			e = c.failed(k, now, derr)
			break
		}
		e = mailSwitchEntry{on: v.Submission != nil && v.Submission.On, known: true, etag: etag, at: now}
	}
	e.gen = gen
	c.mu.Lock()
	if cur, ok := c.entries[k]; !ok || cur.gen <= gen {
		c.entries[k] = e
	}
	c.mu.Unlock()
	return e
}

// failed is a failed read's entry: unknown, logged at most once a
// mailSwitchLogEvery per app.
func (c *mailSwitchCache) failed(k mailSwitchKey, now time.Time, err error) mailSwitchEntry {
	c.mu.Lock()
	last := c.logged[k]
	report := last.IsZero() || now.Sub(last) >= mailSwitchLogEvery
	if report {
		c.logged[k] = now
	}
	c.mu.Unlock()
	if report {
		c.logf("agent: mail switch for %s/%s unreadable: %v (unknown until a read succeeds: each instance's bundle decides its channel)", k.acct, k.app, err)
	}
	return mailSwitchEntry{at: now}
}
