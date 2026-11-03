package edge

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// Visitor identifies the owner of a personal device. Values are supplied by
// the identity provider; the front door sanitizes them before setting headers.
type Visitor struct{ Login, Name, Node string }

type VisitorIdentity interface {
	// Who returns the visitor at remote, or ok=false if unknown.
	Who(ctx context.Context, remote netip.AddrPort) (Visitor, bool, error)
}

const visitorCacheLimit = 4096

type visitorCacheEntry struct {
	visitor Visitor
	ok      bool
	expires time.Time
	ready   chan struct{}
}

type cachedIdentity struct {
	inner   VisitorIdentity
	now     func() time.Time
	mu      sync.Mutex
	entries map[netip.Addr]*visitorCacheEntry
}

// NewCachedIdentity caches identities by unmapped IP for 60 seconds, and
// misses or errors for 5 seconds. Cached errors return an anonymous miss with
// nil error. Deadlines are cached as failures; explicit caller cancellation
// and panics are not cached, so waiters retry.
// At 4096 entries, a new IP resets the cache to bound memory.
func NewCachedIdentity(inner VisitorIdentity, now func() time.Time) VisitorIdentity {
	return &cachedIdentity{inner: inner, now: now, entries: make(map[netip.Addr]*visitorCacheEntry)}
}

func (c *cachedIdentity) Who(ctx context.Context, remote netip.AddrPort) (Visitor, bool, error) {
	key := remote.Addr().Unmap()
	for {
		if err := ctx.Err(); err != nil {
			return Visitor{}, false, err
		}
		c.mu.Lock()
		if entry := c.entries[key]; entry != nil {
			if entry.ready != nil {
				ready := entry.ready
				c.mu.Unlock()
				select {
				case <-ctx.Done():
					return Visitor{}, false, ctx.Err()
				case <-ready:
					continue
				}
			}
			if c.now().Before(entry.expires) {
				visitor, ok := entry.visitor, entry.ok
				c.mu.Unlock()
				return visitor, ok, nil
			}
			delete(c.entries, key)
		}
		if len(c.entries) >= visitorCacheLimit {
			clear(c.entries)
		}
		entry := &visitorCacheEntry{ready: make(chan struct{})}
		c.entries[key] = entry
		c.mu.Unlock()

		return c.lookup(ctx, remote, entry)
	}
}

func (c *cachedIdentity) lookup(ctx context.Context, remote netip.AddrPort, entry *visitorCacheEntry) (Visitor, bool, error) {
	// A canceled lookup or panic must release waiters without leaving a miss.
	// Keep any replacement entry installed after a cap reset. Panics still
	// propagate to the caller, where net/http can recover them as usual.
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if entry.ready != nil {
			key := remote.Addr().Unmap()
			if c.entries[key] == entry {
				delete(c.entries, key)
			}
			close(entry.ready)
			entry.ready = nil
		}
	}()

	// Keep the full AddrPort for the provider. If this caller cancels, the
	// other callers retry under their own contexts instead of caching a miss.
	visitor, ok, err := c.inner.Who(ctx, remote)
	if ctxErr := ctx.Err(); ctxErr != nil {
		if errors.Is(ctxErr, context.Canceled) {
			return Visitor{}, false, ctxErr
		}
		// R11: a deadline is a lookup failure, even if the provider returned
		// an answer after its budget expired. Cache the miss for five seconds.
		err = ctxErr
	}
	if errors.Is(err, context.Canceled) {
		return Visitor{}, false, err
	}
	ttl := 60 * time.Second
	if !ok || err != nil {
		visitor, ok = Visitor{}, false
		ttl = 5 * time.Second
	}
	c.mu.Lock()
	entry.visitor, entry.ok, entry.expires = visitor, ok, c.now().Add(ttl)
	close(entry.ready)
	entry.ready = nil
	c.mu.Unlock()
	return visitor, ok, err
}

// anonymousSource is the front door's shared-machine rule: the devbox's own
// IP (unmapped on both sides), or an exact, case-insensitive shared node name.
// Match Node, not Login: a shared machine identifies its owner, not its user.
func anonymousSource(remote netip.Addr, self netip.Addr, v Visitor, sharedNodes []string) bool {
	if remote.Unmap() == self.Unmap() {
		return true
	}
	for _, node := range sharedNodes {
		if strings.EqualFold(v.Node, node) {
			return true
		}
	}
	return false
}
