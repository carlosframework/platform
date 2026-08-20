package edge

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/release"
)

// certStoreGet is the two-value read the tests want: the Store's third
// return (the etag) is never interesting here.
func certStoreGet(t *testing.T, s release.Store, key string) ([]byte, error) {
	t.Helper()
	b, _, err := s.Get(context.Background(), key)
	return b, err
}

func TestCertKeyShape(t *testing.T) {
	// Pinned: Task 5's mirror lists this exact prefix and Task 6's door ACL
	// test names these exact keys. autocert's cache names go through
	// UNCHANGED — per-host PEM, the account key, HTTP-01 tokens — and so do
	// the wildcard manager's (wildcard.go), which is what lets one mirror of
	// one prefix rebuild a whole cache.
	for name, want := range map[string]string{
		"example.com":             "control/certs/example.com",
		"example.com+rsa":         "control/certs/example.com+rsa",
		"acme_account+key":        "control/certs/acme_account+key",
		"tok+http-01":             "control/certs/tok+http-01",
		"wildcard-go.tito.io.pem": "control/certs/wildcard-go.tito.io.pem",
		"wildcard-account.key":    "control/certs/wildcard-account.key",
	} {
		if got := certKey(name); got != want {
			t.Fatalf("certKey(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestPublishingCacheMirrorsPutsToBucket(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	pc := &publishingCache{inner: autocert.DirCache(t.TempDir()), s: s}
	if err := pc.Put(context.Background(), "example.com", []byte("PEM")); err != nil {
		t.Fatal(err)
	}
	got, err := certStoreGet(t, s, "control/certs/example.com")
	if err != nil || string(got) != "PEM" {
		t.Fatalf("bucket copy = %q, %v", got, err)
	}
	// Local cache also holds it (autocert's own read path keeps working).
	if b, err := pc.Get(context.Background(), "example.com"); err != nil || string(b) != "PEM" {
		t.Fatalf("local copy = %q, %v", b, err)
	}
}

func TestPublishingCacheDeleteRemovesBucketCopy(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	pc := &publishingCache{inner: autocert.DirCache(t.TempDir()), s: s}
	_ = pc.Put(context.Background(), "tok+http-01", []byte("challenge"))
	if err := pc.Delete(context.Background(), "tok+http-01"); err != nil {
		t.Fatal(err)
	}
	if _, err := certStoreGet(t, s, "control/certs/tok+http-01"); err == nil {
		t.Fatal("token must be deleted from bucket after validation")
	}
	if _, err := pc.Get(context.Background(), "tok+http-01"); !errors.Is(err, autocert.ErrCacheMiss) {
		t.Fatalf("local copy after Delete: want ErrCacheMiss, got %v", err)
	}
}

// A renewal writes the SAME key again. A plain create-only Put would lose
// every renewal to a CAS conflict, so the publish is last-writer-wins.
func TestPublishingCacheReplacesAnExistingBucketCopy(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	pc := &publishingCache{inner: autocert.DirCache(t.TempDir()), s: s}
	if err := pc.Put(context.Background(), "example.com", []byte("OLD")); err != nil {
		t.Fatal(err)
	}
	if err := pc.Put(context.Background(), "example.com", []byte("NEW")); err != nil {
		t.Fatal(err)
	}
	got, err := certStoreGet(t, s, "control/certs/example.com")
	if err != nil || string(got) != "NEW" {
		t.Fatalf("bucket copy after renewal = %q, %v — the publish must replace, not create-only", got, err)
	}
}

// failingStore fails every write; reads are the real store's.
type failingStore struct {
	release.Store
	mu     sync.Mutex
	puts   int
	dels   int
	putErr error
}

func (f *failingStore) Put(context.Context, string, []byte, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.puts++
	return "", f.putErr
}

func (f *failingStore) Delete(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dels++
	return errors.New("bucket down")
}

// Local issuance must survive a bucket blip: the cert is on disk, the
// failure is loud, and autocert never sees an error (a returned error would
// abort an issuance that actually succeeded).
func TestPublishingCacheBucketFailureNeverFailsTheLocalOperation(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })

	s := &failingStore{Store: release.NewDirStore(t.TempDir()), putErr: errors.New("bucket down")}
	dir := t.TempDir()
	pc := &publishingCache{inner: autocert.DirCache(dir), s: s}

	if err := pc.Put(context.Background(), "example.com", []byte("PEM")); err != nil {
		t.Fatalf("Put must not fail on a bucket error: %v", err)
	}
	if b, err := pc.Get(context.Background(), "example.com"); err != nil || string(b) != "PEM" {
		t.Fatalf("local copy = %q, %v — local durability comes first", b, err)
	}
	if err := pc.Delete(context.Background(), "example.com"); err != nil {
		t.Fatalf("Delete must not fail on a bucket error: %v", err)
	}
	if out := buf.String(); !strings.Contains(out, "certsync: bucket publish failed") ||
		!strings.Contains(out, "certsync: bucket delete failed") {
		t.Fatalf("a bucket failure must be loud; log was:\n%s", out)
	}
}

// The gate is the whole point: only the housekeeper publishes. A non-issuer
// keeps its local cache (it must still serve) and writes nothing.
func TestPublishingCacheNonIssuerPublishesNothing(t *testing.T) {
	s := &failingStore{Store: release.NewDirStore(t.TempDir())}
	pc := &publishingCache{
		inner:  autocert.DirCache(t.TempDir()),
		s:      s,
		issuer: func() (context.Context, bool) { return nil, false },
	}
	if err := pc.Put(context.Background(), "example.com", []byte("PEM")); err != nil {
		t.Fatal(err)
	}
	if err := pc.Delete(context.Background(), "example.com"); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.puts != 0 || s.dels != 0 {
		t.Fatalf("non-issuer touched the bucket: %d put(s), %d delete(s)", s.puts, s.dels)
	}
}

// hangingStore blocks every write until its context ends — a bucket that has
// stopped answering rather than one that refuses.
type hangingStore struct {
	release.Store
	mu      sync.Mutex
	entered int
}

func (h *hangingStore) enter() {
	h.mu.Lock()
	h.entered++
	h.mu.Unlock()
}

func (h *hangingStore) Get(ctx context.Context, _ string) ([]byte, string, error) {
	h.enter()
	<-ctx.Done()
	return nil, "", ctx.Err()
}

func (h *hangingStore) Put(ctx context.Context, _ string, _ []byte, _ string) (string, error) {
	h.enter()
	<-ctx.Done()
	return "", ctx.Err()
}

func (h *hangingStore) Delete(ctx context.Context, _ string) error {
	h.enter()
	<-ctx.Done()
	return ctx.Err()
}

// autocert calls Delete while holding challengeMu for write, and serves
// tls-alpn-01 handshakes and :80 challenge requests under that same mutex —
// so a publish that waits on a stalled bucket wedges the issuer's front
// door. Every bucket call gets its own budget.
func TestPublishingCacheBoundsHowLongABucketCanStall(t *testing.T) {
	prev := certPublishTimeout
	certPublishTimeout = 40 * time.Millisecond
	t.Cleanup(func() { certPublishTimeout = prev })
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	s := &hangingStore{}
	dir := t.TempDir()
	pc := &publishingCache{inner: autocert.DirCache(dir), s: s}

	for _, step := range []struct {
		name string
		run  func() error
	}{
		{"Put", func() error { return pc.Put(context.Background(), "tok+http-01", []byte("challenge")) }},
		{"Delete", func() error { return pc.Delete(context.Background(), "tok+http-01") }},
	} {
		start := time.Now()
		if err := step.run(); err != nil {
			t.Fatalf("%s on a stalled bucket: %v", step.name, err)
		}
		if took := time.Since(start); took > 2*time.Second {
			t.Fatalf("%s waited %s on a stalled bucket — the publish must carry its own budget", step.name, took)
		}
	}
	if s.entered == 0 {
		t.Fatal("test bug: the bucket was never called")
	}
	// The local half completed both times, which is the half that matters.
	if _, err := pc.Get(context.Background(), "tok+http-01"); !errors.Is(err, autocert.ErrCacheMiss) {
		t.Fatalf("local delete did not happen: %v", err)
	}
}

// ctxAwareStore refuses work on a dead context, the way a real S3 client
// does and the local DirStore (which ignores its context) does not.
type ctxAwareStore struct{ release.Store }

func (c ctxAwareStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	return c.Store.Get(ctx, key)
}

func (c ctxAwareStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return c.Store.Put(ctx, key, body, ifMatch)
}

func (c ctxAwareStore) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.Store.Delete(ctx, key)
}

// A cancelled order still has to clean up its challenge token: the delete
// runs on a context detached from the caller's.
func TestPublishingCacheDeletesEvenUnderACancelledCaller(t *testing.T) {
	s := ctxAwareStore{release.NewDirStore(t.TempDir())}
	pc := &publishingCache{inner: autocert.DirCache(t.TempDir()), s: s}
	if err := pc.Put(context.Background(), "tok+http-01", []byte("challenge")); err != nil {
		t.Fatal(err)
	}
	dead, cancel := context.WithCancel(context.Background())
	cancel()
	_ = pc.Delete(dead, "tok+http-01")
	if _, err := certStoreGet(t, s, "control/certs/tok+http-01"); err == nil {
		t.Fatal("an abandoned order must still take its token out of the bucket")
	}
}

// ---- the issuance gate ------------------------------------------------------

func testIssuerEdge(hosts ...string) *Edge {
	e := &Edge{}
	m := map[string]upstream{}
	for _, h := range hosts {
		m[h] = upstream{}
	}
	e.upstreams.Store(&m)
	return e
}

// seedCachedCert writes a cert for host into cache in autocert's own entry
// shape (private key PEM, then the chain) — what a previous process, or Task
// 5's mirror, leaves on a box's disk.
func seedCachedCert(t *testing.T, cache autocert.Cache, parent, host string) {
	t.Helper()
	cert, key := selfSignedWildcard(t, parent, time.Now().Add(60*24*time.Hour))
	raw, err := encodeWildcardPEM(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := cache.Put(context.Background(), host, raw); err != nil {
		t.Fatal(err)
	}
}

// ecdsaHello is a handshake that supports ECDSA, so autocert looks under the
// bare host name rather than "<host>+rsa".
func ecdsaHello(host string) *tls.ClientHelloInfo {
	return &tls.ClientHelloInfo{
		ServerName:       host,
		SignatureSchemes: []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256},
		SupportedCurves:  []tls.CurveID{tls.CurveP256},
		CipherSuites:     []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
	}
}

// offlineManager is a real autocert.Manager pointed at a dead directory, so
// a test that accidentally reaches the ordering path fails offline and fast
// instead of dialling Let's Encrypt.
func offlineManager(t *testing.T, cache autocert.Cache, pol autocert.HostPolicy) *autocert.Manager {
	return &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		Cache:      cache,
		HostPolicy: pol,
		Client:     &acme.Client{DirectoryURL: deadDirectory(t)},
	}
}

// A box with no deployment store has nothing to publish to AND nothing to
// mirror from — fleet boxes (barred from control/certs/** by the door ACL),
// boxes with no bucket or dir, and bucket-without-pubkey boxes. Gating those
// would leave them permanently certificate-less, because autocert consults
// HostPolicy BEFORE its cache lookup: no orders and no serving either.
func TestNoStoreEdgeKeepsIssuingAndServingWithTheGateShut(t *testing.T) {
	const parent, host = "bab.oncarlos.com", "app.bab.oncarlos.com"
	dir := autocert.DirCache(t.TempDir())
	seedCachedCert(t, dir, parent, host)

	e := testIssuerEdge(host)
	e.issuer = func() (context.Context, bool) { return nil, false } // never holds

	cache := e.armCertIssuance(dir) // no staticStore
	if _, wrapped := cache.(*publishingCache); wrapped {
		t.Fatal("no deployment store: there is nothing to publish through")
	}
	if _, ok := e.issuerGate(); !ok {
		t.Fatal("the gate must be cleared, so the wildcard path is ungated too")
	}
	got, err := offlineManager(t, cache, e.issuerHostPolicy()).GetCertificate(ecdsaHello(host))
	if err != nil {
		t.Fatalf("a box with no mirror must keep serving its own cache: %v", err)
	}
	if got.Leaf == nil || got.Leaf.VerifyHostname(host) != nil {
		t.Fatalf("served cert does not cover %s", host)
	}
}

// The same edge WITH a store stays gated: the refusal is the gate's, and the
// cert it declines to serve is sitting right there on disk — which is the
// whole reason Task 5's mirror layer has to sit behind this.
func TestStoreBackedEdgeStaysGated(t *testing.T) {
	const parent, host = "bab.oncarlos.com", "app.bab.oncarlos.com"
	dir := autocert.DirCache(t.TempDir())
	seedCachedCert(t, dir, parent, host)

	e := testIssuerEdge(host)
	e.staticStore = release.NewDirStore(t.TempDir())
	e.issuer = func() (context.Context, bool) { return nil, false }

	cache := e.armCertIssuance(dir)
	if _, wrapped := cache.(*publishingCache); !wrapped {
		t.Fatal("a deployment store means every artifact publishes")
	}
	if _, err := cache.Get(context.Background(), host); err != nil {
		t.Fatalf("test bug: the local cert should still be readable: %v", err)
	}
	_, err := offlineManager(t, cache, e.issuerHostPolicy()).GetCertificate(ecdsaHello(host))
	if !errors.Is(err, errNotIssuer) {
		t.Fatalf("non-issuer with a mirror behind it = %v, want errNotIssuer", err)
	}
}

func TestHostPolicyUngatedIsTodaysBehaviour(t *testing.T) {
	e := testIssuerEdge("app.bab.oncarlos.com")
	pol := e.issuerHostPolicy()
	if err := pol(context.Background(), "app.bab.oncarlos.com"); err != nil {
		t.Fatalf("no gate configured (carlos edge, single box): want issuance allowed, got %v", err)
	}
	if err := pol(context.Background(), "stranger.example"); err == nil {
		t.Fatal("unknown host must still be refused")
	} else if errors.Is(err, errNotIssuer) {
		t.Fatalf("unknown host must be refused as unknown, not as not-issuer: %v", err)
	}
}

func TestHostPolicyRefusesOrdersOnANonIssuer(t *testing.T) {
	e := testIssuerEdge("app.bab.oncarlos.com")
	e.issuer = func() (context.Context, bool) { return nil, false }
	err := e.issuerHostPolicy()(context.Background(), "app.bab.oncarlos.com")
	if !errors.Is(err, errNotIssuer) {
		t.Fatalf("non-issuer HostPolicy = %v, want errNotIssuer", err)
	}
}

func TestHostPolicyAllowsOrdersWhileHolding(t *testing.T) {
	e := testIssuerEdge("app.bab.oncarlos.com")
	e.issuer = func() (context.Context, bool) { return context.Background(), true }
	if err := e.issuerHostPolicy()(context.Background(), "app.bab.oncarlos.com"); err != nil {
		t.Fatalf("issuer HostPolicy = %v, want nil", err)
	}
}

// ---- the wildcard (DNS-01) gate --------------------------------------------

// countingCache counts Gets per key — the wildcard order path's first cache
// read is its ACME account key, so "did an order start?" is observable
// without a CA.
type countingCache struct {
	autocert.Cache
	mu   sync.Mutex
	gets map[string]int
}

func newCountingCache(t *testing.T) *countingCache {
	return &countingCache{Cache: autocert.DirCache(t.TempDir()), gets: map[string]int{}}
}

func (c *countingCache) Get(ctx context.Context, key string) ([]byte, error) {
	c.mu.Lock()
	c.gets[key]++
	c.mu.Unlock()
	return c.Cache.Get(ctx, key)
}

func (c *countingCache) count(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gets[key]
}

// deadDirectory is an ACME directory URL nothing is listening on, so an
// order that DOES start fails immediately and offline.
func deadDirectory(t *testing.T) string {
	srv := httptest.NewServer(nil)
	url := srv.URL + "/directory"
	srv.Close()
	return url
}

func wildcardGateManager(t *testing.T, cache autocert.Cache) *wildcardManager {
	w := newWildcardManager([]string{"go.tito.io"}, "", func() []string { return nil }, nil, "", cache, &fakeDNS{})
	w.directory = deadDirectory(t)
	w.refresh()
	return w
}

func TestWildcardPassDoesNotOrderOnANonIssuer(t *testing.T) {
	cache := newCountingCache(t)
	w := wildcardGateManager(t, cache)
	w.issuer = func() (context.Context, bool) { return nil, false }

	// A stood-down pass comes back within the hour: the next one is what
	// loads the issuer's wildcard out of this box's cache and into memory.
	if delay := w.pass(); delay > time.Hour {
		t.Fatalf("non-issuer pass delay = %s, want <= 1h", delay)
	}

	if n := cache.count(wildcardAccountKeyName); n != 0 {
		t.Fatalf("a non-issuer started an ACME order (%d account-key read(s))", n)
	}
	if w.backingOff("go.tito.io", time.Now()) {
		t.Fatal("standing down is not a failure: it must not arm the per-parent backoff")
	}
}

func TestWildcardPassOrdersWhileHolding(t *testing.T) {
	cache := newCountingCache(t)
	w := wildcardGateManager(t, cache)
	w.issuer = func() (context.Context, bool) { return context.Background(), true }

	w.pass()

	if n := cache.count(wildcardAccountKeyName); n == 0 {
		t.Fatal("the issuer must attempt the order (no account-key read happened)")
	}
	if !w.backingOff("go.tito.io", time.Now()) {
		t.Fatal("a failed order must arm the per-parent backoff")
	}
}

// The order runs under the HOLDING's context, so a stand-down mid-order is
// observable inside the order rather than at the next 12h tick.
func TestWildcardOrderRunsUnderTheHoldingContext(t *testing.T) {
	cache := newCountingCache(t)
	w := wildcardGateManager(t, cache)
	held, standDown := context.WithCancel(context.Background())
	w.issuer = func() (context.Context, bool) { return held, true }
	standDown()

	w.pass()

	// The account key read is the first thing obtain does; with the holding
	// already cancelled the order must not have reached the CA. The cache is
	// context-free, so what this pins is that the cancelled context is the
	// one the order carries: obtain fails before any network call.
	if err := held.Err(); err == nil {
		t.Fatal("test bug: the holding should be cancelled")
	}
	w.mu.Lock()
	got := w.certs["go.tito.io"]
	w.mu.Unlock()
	if got != nil {
		t.Fatal("an order under a cancelled holding must not produce a cert")
	}
}

func TestWildcardUngatedOrdersAsToday(t *testing.T) {
	cache := newCountingCache(t)
	w := wildcardGateManager(t, cache) // no issuer gate at all
	w.pass()
	if n := cache.count(wildcardAccountKeyName); n == 0 {
		t.Fatal("with no gate configured (carlos edge, single box) issuance must run exactly as today")
	}
}
