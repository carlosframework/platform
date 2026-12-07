package edge

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/release"
)

// #1734 R5/R5+: no ACME order (and no account) before the first mirror and
// home map passes have finished, bounded; R6: a wildcard the mirror
// rewrites is served at once.

// An issuer whose local cache is empty, with the deployment's wildcard in a
// held store: its first pass orders nothing while the listing is held, and
// once the mirror lands the wildcard it loads it and orders nothing.
func TestIssuerOrdersNothingBeforeTheFirstMirrorPass(t *testing.T) {
	const parent = "go.tito.io"
	store := release.NewDirStore(t.TempDir())
	wc, key := selfSignedWildcard(t, parent, time.Now().Add(80*24*time.Hour))
	pem, err := encodeWildcardPEM(wc, key)
	if err != nil {
		t.Fatal(err)
	}
	putBucket(t, store, wildcardPEMKey(parent), pem)
	held := newHeldStore(store)

	cache := newCountingCache(t)
	w := wildcardGateManager(t, cache) // issuer (ungated), DNS present
	m := newCertMirror(held, cache.Cache)
	attachWildcardToMirror(m, w)

	g := newOrderGate()
	waiting := make(chan struct{})
	g.waiting = func() { close(waiting) }
	w.orders = g
	g.start(m.firstDone)

	stop := make(chan struct{})
	loopDone := make(chan struct{})
	go func() { m.runFromStart(stop); close(loopDone) }()
	// The store is released before the loop is joined, on every exit
	// (Astra r2): a loop held in the store would never end.
	defer func() { held.release(); close(stop); <-loopDone }()

	passed := make(chan struct{})
	go func() { w.pass(); close(passed) }()
	awaitClosed(t, waiting, "the pass to wait at the order gate")
	if n := cache.count(wildcardAccountKeyName); n != 0 {
		t.Fatalf("an order started (%d account-key read(s)) before the first mirror pass", n)
	}
	held.release()
	select {
	case <-passed:
	case <-time.After(30 * time.Second):
		t.Fatal("the first pass never finished after the mirror landed")
	}
	if n := cache.count(wildcardAccountKeyName); n != 0 {
		t.Fatalf("an order started (%d account-key read(s)) for a wildcard the bucket held", n)
	}
	if c := w.certFor("x." + parent); c == nil {
		t.Fatal("the mirrored wildcard is not served")
	}
}

// The handshake path refuses to order before the gate opens; serving a
// cached certificate is the mirror's and the local cache's, not autocert's.
func TestIssuerHostPolicyRefusesBeforeTheOrderGateOpens(t *testing.T) {
	e, _ := purgeEdge(t, "pol.example.com", false, func(http.ResponseWriter, *http.Request) {})
	e.orders = newOrderGate()
	policy := e.issuerHostPolicy()
	if err := policy(context.Background(), "pol.example.com"); err == nil {
		t.Fatal("the issuer's policy allowed an order before the first mirror pass")
	}
	e.orders.open()
	if err := policy(context.Background(), "pol.example.com"); err != nil {
		t.Fatalf("after the gate opened: %v", err)
	}
}

// The gate opens by itself at its bound when a pass never finishes (a dead
// store behaves as before #1734).
func TestOrderGateOpensAtItsBound(t *testing.T) {
	old := orderGateBound
	orderGateBound = 10 * time.Millisecond
	t.Cleanup(func() { orderGateBound = old })
	g := newOrderGate()
	g.start(make(chan struct{}))
	g.Wait()
	if !g.Ready() {
		t.Fatal("the gate is shut after Wait returned")
	}
}

// R6: a wildcard loaded from disk at start, still valid, is replaced the
// moment the mirror writes a newer one: the served certificate changes.
func TestMirroredWildcardChangeReplacesTheServedCert(t *testing.T) {
	const parent = "go.tito.io"
	local := autocert.DirCache(t.TempDir())
	old, oldKey := selfSignedWildcard(t, parent, time.Now().Add(60*24*time.Hour))
	oldPEM, err := encodeWildcardPEM(old, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := local.Put(context.Background(), wildcardPEMKey(parent), oldPEM); err != nil {
		t.Fatal(err)
	}
	w := newWildcardManager([]string{parent}, "", func() []string { return nil }, nil, "", local, nil)
	w.refresh()
	w.loadCachedParents()
	before := w.certFor("x." + parent)
	if before == nil {
		t.Fatal("the cached wildcard is not served")
	}

	store := release.NewDirStore(t.TempDir())
	fresh, freshKey := selfSignedWildcard(t, parent, time.Now().Add(85*24*time.Hour))
	freshPEM, err := encodeWildcardPEM(fresh, freshKey)
	if err != nil {
		t.Fatal(err)
	}
	putBucket(t, store, wildcardPEMKey(parent), freshPEM)
	held := newHeldStore(store)
	m := newCertMirror(held, local)
	attachWildcardToMirror(m, w)
	done := make(chan error, 1)
	go func() { done <- m.Refresh(context.Background()) }()
	<-held.first()
	if c := w.certFor("x." + parent); !c.Leaf.NotAfter.Equal(before.Leaf.NotAfter) {
		t.Fatal("the served wildcard changed before the mirror landed")
	}
	held.release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	after := w.certFor("x." + parent)
	if after == nil || !after.Leaf.NotAfter.Equal(fresh.Leaf.NotAfter) {
		t.Fatalf("served wildcard expires %v after the mirror wrote one expiring %v: still the old one", after.Leaf.NotAfter, fresh.Leaf.NotAfter)
	}
}

// flakyPutCache fails every Put while fail is set.
type flakyPutCache struct {
	autocert.Cache
	fail atomic.Bool
}

func (c *flakyPutCache) Put(ctx context.Context, key string, data []byte) error {
	if c.fail.Load() {
		return errors.New("disk full")
	}
	return c.Cache.Put(ctx, key, data)
}

// R15: the served wildcard follows the local cache, not the bucket: when
// the mirror's write of a new PEM fails, the old certificate stays served;
// when a later pass retries the write (the bucket unchanged) and it lands,
// the new one is served at once.
func TestWildcardReloadsWhenARetriedLocalWriteLands(t *testing.T) {
	const parent = "go.tito.io"
	dir := autocert.DirCache(t.TempDir())
	old, oldKey := selfSignedWildcard(t, parent, time.Now().Add(60*24*time.Hour))
	oldPEM, err := encodeWildcardPEM(old, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := dir.Put(context.Background(), wildcardPEMKey(parent), oldPEM); err != nil {
		t.Fatal(err)
	}
	w := newWildcardManager([]string{parent}, "", func() []string { return nil }, nil, "", dir, nil)
	w.refresh()
	w.loadCachedParents()

	store := release.NewDirStore(t.TempDir())
	fresh, freshKey := selfSignedWildcard(t, parent, time.Now().Add(85*24*time.Hour))
	freshPEM, err := encodeWildcardPEM(fresh, freshKey)
	if err != nil {
		t.Fatal(err)
	}
	putBucket(t, store, wildcardPEMKey(parent), freshPEM)
	local := &flakyPutCache{Cache: dir}
	local.fail.Store(true)
	m := newCertMirror(store, local)
	attachWildcardToMirror(m, w)
	if err := m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := w.certFor("x." + parent); !c.Leaf.NotAfter.Equal(old.Leaf.NotAfter) {
		t.Fatalf("served wildcard expires %v while the local write failed, want the old one", c.Leaf.NotAfter)
	}
	local.fail.Store(false)
	if err := m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := w.certFor("x." + parent); !c.Leaf.NotAfter.Equal(fresh.Leaf.NotAfter) {
		t.Fatalf("served wildcard expires %v after the retried write landed, want %v", c.Leaf.NotAfter, fresh.Leaf.NotAfter)
	}
}
