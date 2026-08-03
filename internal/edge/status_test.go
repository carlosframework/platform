// Tests for statusHandler's /ledgers/ branch (status.go). The three fleet
// routes are exercised end-to-end through the Edge in edge_test.go
// (TestStatusRoute*); the ledger branch has no per-route config of its own,
// so these drive the handler directly — same fake-clock/tiny-TTL seam.
package edge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/ledger"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// seedLedger writes one real chained entry, one blob and the app's opt-in
// manifest THROUGH the ledger package, so the keys under test are byte-for-
// byte the keys production writes (the whole point of the 1:1 URL↔key map).
func seedLedger(t *testing.T, st release.Store, public bool) (entryKey, blobSHA string) {
	t.Helper()
	ctx := context.Background()
	a, err := ledger.Append(ctx, st, "bab", "platform", "carbon", "w",
		json.RawMessage(`{"n":1}`),
		func() time.Time { return time.Date(2026, 8, 3, 21, 0, 0, 0, time.UTC) })
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	sha, err := ledger.PutBlob(ctx, st, "bab", "platform", "carbon", []byte("blobby"))
	if err != nil {
		t.Fatalf("put blob: %v", err)
	}
	if err := ledger.WriteManifest(ctx, st, "bab", "platform",
		ledger.Manifest{Public: public, Ledgers: []string{"carbon"}, Title: "CARLOS"}); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	return a.Key, sha
}

func getStatus(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "http://status.test"+path, nil))
	return rr
}

// TestLedgerServingPublic: with public:true, every object the ledger package
// writes is fetchable at the path that equals its bucket key, with the
// content type a browser (and `carlos ledger verify -url`) expects.
func TestLedgerServingPublic(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	entryKey, blobSHA := seedLedger(t, st, true)
	h := newStatusHandler(st)

	// [contentType, cacheControl]: the mutable pair carries no Cache-Control
	// (freshness is the handler's own 60s TTL); the content-addressed pair
	// carries the immutable year, because it is cached by clients and CDNs
	// instead of in this process.
	for path, want := range map[string][2]string{
		"/ledgers/bab/platform/ledgers.json":            {"application/json", ""},
		"/ledgers/bab/platform/carbon/HEAD.json":        {"application/json", ""},
		"/" + entryKey:                                  {"application/json", ledgerImmutableCacheControl},
		"/ledgers/bab/platform/carbon/blobs/" + blobSHA: {"application/octet-stream", ledgerImmutableCacheControl},
	} {
		rr := getStatus(t, h, path)
		if rr.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", path, rr.Code)
			continue
		}
		if ct := rr.Header().Get("Content-Type"); ct != want[0] {
			t.Errorf("GET %s Content-Type = %q, want %q", path, ct, want[0])
		}
		if cc := rr.Header().Get("Cache-Control"); cc != want[1] {
			t.Errorf("GET %s Cache-Control = %q, want %q", path, cc, want[1])
		}
		// Ledger bytes are arbitrary tenant content served from the status
		// host's own origin: every shape must refuse content sniffing.
		if xcto := rr.Header().Get("X-Content-Type-Options"); xcto != "nosniff" {
			t.Errorf("GET %s X-Content-Type-Options = %q, want nosniff", path, xcto)
		}
	}
	if body := getStatus(t, h, "/ledgers/bab/platform/carbon/blobs/"+blobSHA).Body.String(); body != "blobby" {
		t.Errorf("blob body = %q, want %q", body, "blobby")
	}
}

// TestLedgerServingFailClosed: every way of NOT being a published public
// object answers the same plain 404 — a non-public app must be
// indistinguishable from an app that does not exist.
func TestLedgerServingFailClosed(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	entryKey, blobSHA := seedLedger(t, st, false) // chain exists, manifest says NOT public
	// An app whose manifest exists but is unparseable must also fail closed.
	if _, err := st.Put(context.Background(), ledger.ManifestKey("bab", "broken"),
		[]byte("{not json"), ""); err != nil {
		t.Fatalf("seed broken manifest: %v", err)
	}
	h := newStatusHandler(st)

	for _, path := range []string{
		"/ledgers/bab/platform/carbon/HEAD.json",
		"/ledgers/bab/platform/ledgers.json",
		"/" + entryKey,
		"/ledgers/bab/platform/carbon/blobs/" + blobSHA,
		"/ledgers/bab/broken/ledgers.json",           // manifest unparseable
		"/ledgers/nope/nothing/carbon/HEAD.json",     // no manifest at all
		"/ledgers/bab/platform/carbon/../../secrets", // traversal shape
		"/ledgers/bab",                               // too-short path
		"/ledgers/bab/platform",                      // too-short path
		"/ledgers/",                                  // bare prefix
	} {
		rr := getStatus(t, h, path)
		if rr.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rr.Code)
		}
	}

	// Byte-identical bodies: the private app and the app that was never
	// created must not be told apart by their 404s.
	private := getStatus(t, h, "/ledgers/bab/platform/ledgers.json")
	absent := getStatus(t, h, "/ledgers/nope/nothing/ledgers.json")
	if private.Body.String() != absent.Body.String() {
		t.Errorf("404 bodies differ: private %q vs absent %q", private.Body.String(), absent.Body.String())
	}
}

// appendTo adds one entry to another ledger of the same app, so a test can
// have a published and an unpublished chain side by side.
func appendTo(t *testing.T, st release.Store, name string) string {
	t.Helper()
	a, err := ledger.Append(context.Background(), st, "bab", "platform", name, "w",
		json.RawMessage(`{"n":2}`),
		func() time.Time { return time.Date(2026, 8, 3, 22, 0, 0, 0, time.UTC) })
	if err != nil {
		t.Fatalf("append %s: %v", name, err)
	}
	return a.Key
}

// TestLedgerAllowlistIsPerLedger: Manifest.Ledgers is an allowlist, not an
// index. An account accrues chains privately, so public:true on the app must
// not publish every chain it has ever written — only the ones it names.
func TestLedgerAllowlistIsPerLedger(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	seedLedger(t, st, true) // manifest publishes "carbon" only
	ironEntry := appendTo(t, st, "iron")
	ironSHA, err := ledger.PutBlob(context.Background(), st, "bab", "platform", "iron", []byte("ironblob"))
	if err != nil {
		t.Fatalf("put iron blob: %v", err)
	}
	h := newStatusHandler(st)

	if rr := getStatus(t, h, "/ledgers/bab/platform/carbon/HEAD.json"); rr.Code != http.StatusOK {
		t.Fatalf("published ledger = %d, want 200", rr.Code)
	}
	absent := getStatus(t, h, "/ledgers/nope/nothing/carbon/HEAD.json")
	for _, path := range []string{
		"/ledgers/bab/platform/iron/HEAD.json",
		"/" + ironEntry,
		"/ledgers/bab/platform/iron/blobs/" + ironSHA,
	} {
		rr := getStatus(t, h, path)
		if rr.Code != http.StatusNotFound {
			t.Errorf("unpublished ledger GET %s = %d, want 404", path, rr.Code)
			continue
		}
		if rr.Body.String() != absent.Body.String() {
			t.Errorf("GET %s 404 body %q differs from an absent app's %q",
				path, rr.Body.String(), absent.Body.String())
		}
	}

	// An empty list publishes nothing but the app's own index.
	if err := ledger.WriteManifest(context.Background(), st, "bab", "platform",
		ledger.Manifest{Public: true, Ledgers: nil, Title: "CARLOS"}); err != nil {
		t.Fatalf("rewrite manifest: %v", err)
	}
	h2 := newStatusHandler(st) // fresh handler: don't wait out the 60s TTL
	if rr := getStatus(t, h2, "/ledgers/bab/platform/ledgers.json"); rr.Code != http.StatusOK {
		t.Errorf("ledgers.json with an empty list = %d, want 200 (the app's own index)", rr.Code)
	}
	for _, path := range []string{
		"/ledgers/bab/platform/carbon/HEAD.json",
		"/ledgers/bab/platform/iron/HEAD.json",
	} {
		if rr := getStatus(t, h2, path); rr.Code != http.StatusNotFound {
			t.Errorf("GET %s with an empty allowlist = %d, want 404", path, rr.Code)
		}
	}
}

// TestLedgerBlobContentTypeComesFromShape: a blob is named by its sha256 and
// nothing stops a tenant uploading one whose name ends ".json" — the content
// type must come from the path SHAPE, not from a suffix probe on the key.
func TestLedgerBlobContentTypeComesFromShape(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	seedLedger(t, st, true)
	if _, err := st.Put(context.Background(),
		"ledgers/bab/platform/carbon/blobs/deadbeef.json", []byte(`{"not":"json-typed"}`), ""); err != nil {
		t.Fatalf("seed blob: %v", err)
	}
	rr := getStatus(t, newStatusHandler(st), "/ledgers/bab/platform/carbon/blobs/deadbeef.json")
	if rr.Code != http.StatusOK {
		t.Fatalf("blob = %d, want 200", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); ct != "application/octet-stream" {
		t.Errorf("blob Content-Type = %q, want application/octet-stream", ct)
	}
}

// TestLedgerServingNeverLeavesPrefix: a public manifest buys access to that
// app's own ledger subtree and nothing else — no encoded traversal reaches a
// key outside it.
func TestLedgerServingNeverLeavesPrefix(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	seedLedger(t, st, true)
	if _, err := st.Put(context.Background(), "status/fleet.json", []byte(`{"fleet":true}`), ""); err != nil {
		t.Fatalf("seed fleet: %v", err)
	}
	if _, err := st.Put(context.Background(), "apps/bab/platform/config.json", []byte(`{"secret":true}`), ""); err != nil {
		t.Fatalf("seed app config: %v", err)
	}
	h := newStatusHandler(st)

	for _, path := range []string{
		"/ledgers/bab/platform/%2e%2e/%2e%2e/%2e%2e/status/fleet.json",
		"/ledgers/bab/platform/../../../apps/bab/platform/config.json",
		"/ledgers/bab/platform/carbon/%2e%2e/%2e%2e/%2e%2e/%2e%2e/apps/bab/platform/config.json",
		"/ledgers/bab/platform//../../apps/bab/platform/config.json",
	} {
		rr := getStatus(t, h, path)
		if rr.Code == http.StatusOK {
			t.Errorf("GET %s = 200 %q — escaped the app's ledger subtree", path, rr.Body.String())
		}
	}
}

// TestLedgerServingOnlyLedgerShapes: even inside a public app's own subtree
// the handler serves only the four object shapes the ledger primitive
// defines; anything else that happens to be under the prefix stays private.
func TestLedgerServingOnlyLedgerShapes(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	seedLedger(t, st, true)
	ctx := context.Background()
	for _, key := range []string{
		"ledgers/bab/platform/notes.txt",
		"ledgers/bab/platform/other.json",
		"ledgers/bab/platform/carbon/notes.txt",
		"ledgers/bab/platform/carbon/entries/raw.bin",
		"ledgers/bab/platform/carbon/blobs/deep/nested",
	} {
		if _, err := st.Put(ctx, key, []byte("private"), ""); err != nil {
			t.Fatalf("seed %s: %v", key, err)
		}
	}
	h := newStatusHandler(st)
	for _, key := range []string{
		"ledgers/bab/platform/notes.txt",
		"ledgers/bab/platform/other.json",
		"ledgers/bab/platform/carbon/notes.txt",
		"ledgers/bab/platform/carbon/entries/raw.bin",
		"ledgers/bab/platform/carbon/blobs/deep/nested",
	} {
		if rr := getStatus(t, h, "/"+key); rr.Code != http.StatusNotFound {
			t.Errorf("GET /%s = %d, want 404", key, rr.Code)
		}
	}
}

// TestLedgerServingMissingObjectIs404: under a public app, an object that
// isn't there is a 404 — the 503 "nothing honest left to serve" contract
// belongs to the fleet page's own three objects, not to ledger reads.
func TestLedgerServingMissingObjectIs404(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	seedLedger(t, st, true)
	h := newStatusHandler(st)
	for _, path := range []string{
		"/ledgers/bab/platform/nosuch/HEAD.json",
		"/ledgers/bab/platform/carbon/entries/20260101T000000Z-deadbeefcafe.json",
		"/ledgers/bab/platform/carbon/blobs/" + ledger.SHA256Hex([]byte("absent")),
	} {
		if rr := getStatus(t, h, path); rr.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rr.Code)
		}
	}
}

// cacheKeys snapshots the handler's in-memory cache under its own lock.
func cacheKeys(h *statusHandler) map[string]bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	keys := make(map[string]bool, len(h.cache))
	for k := range h.cache {
		keys[k] = true
	}
	return keys
}

// TestLedgerCacheClasses is the memory-safety pin: a public ledger has
// unboundedly many entries and blobs (blobs up to 4 MiB), so serving them
// must NOT put anything in the handler's never-evicting cache — otherwise
// anyone on the internet could pin arbitrary edge memory just by walking a
// public chain. Only the mutable, bounded set (one ledgers.json per public
// app, one HEAD.json per ledger) is cached.
func TestLedgerCacheClasses(t *testing.T) {
	dir := t.TempDir()
	st := release.NewDirStore(dir)
	entryKey, blobSHA := seedLedger(t, st, true)
	h := newStatusHandler(st)

	entryPath, blobPath := "/"+entryKey, "/ledgers/bab/platform/carbon/blobs/"+blobSHA
	if rr := getStatus(t, h, entryPath); rr.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200", entryPath, rr.Code)
	}
	if rr := getStatus(t, h, blobPath); rr.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200", blobPath, rr.Code)
	}
	keys := cacheKeys(h)
	if keys[entryKey] || keys["ledgers/bab/platform/carbon/blobs/"+blobSHA] {
		t.Errorf("immutable objects were cached in-process: %v", keys)
	}
	// The gate itself is cached — that read is what bounds the map.
	if want := ledger.ManifestKey("bab", "platform"); !keys[want] {
		t.Errorf("manifest %s not cached: %v", want, keys)
	}
	if len(keys) != 1 {
		t.Errorf("cache holds %d keys, want only the manifest: %v", len(keys), keys)
	}

	// Serving HEAD.json adds exactly one more key (the mutable class).
	if rr := getStatus(t, h, "/ledgers/bab/platform/carbon/HEAD.json"); rr.Code != http.StatusOK {
		t.Fatalf("GET HEAD.json = %d, want 200", rr.Code)
	}
	if keys = cacheKeys(h); len(keys) != 2 || !keys[ledger.HeadKey("bab", "platform", "carbon")] {
		t.Errorf("after HEAD.json the cache holds %v, want manifest + HEAD", keys)
	}

	// A miss never grows the map: probing sqids that do not exist must not
	// be a way to allocate memory in the edge (get only records an entry
	// after a SUCCESSFUL store read).
	for i, p := range []string{
		"/ledgers/nope/nothing/ledgers.json",
		"/ledgers/nope/nothing/carbon/HEAD.json",
		"/ledgers/bab/platform/carbon/entries/20260101T000000Z-000000000000.json",
	} {
		if rr := getStatus(t, h, p); rr.Code != http.StatusNotFound {
			t.Fatalf("probe %d (%s) = %d, want 404", i, p, rr.Code)
		}
	}
	if after := cacheKeys(h); len(after) != 2 {
		t.Errorf("probing grew the cache to %v", after)
	}

	// And because entries are not cached at all, removing the backing
	// object is visible immediately — no stale copy is held anywhere in
	// this process, even though the manifest gate is still cached.
	if err := os.Remove(filepath.Join(dir, filepath.FromSlash(entryKey))); err != nil {
		t.Fatalf("remove entry: %v", err)
	}
	if rr := getStatus(t, h, entryPath); rr.Code != http.StatusNotFound {
		t.Errorf("removed entry = %d, want 404 (nothing cached in-process)", rr.Code)
	}
}

// countingStore records how many times each key is read, so a test can
// assert what a request COST rather than only what it answered.
type countingStore struct {
	release.Store
	mu   sync.Mutex
	gets map[string]int
}

func newCountingStore(st release.Store) *countingStore {
	return &countingStore{Store: st, gets: make(map[string]int)}
}

func (c *countingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.mu.Lock()
	c.gets[key]++
	c.mu.Unlock()
	return c.Store.Get(ctx, key)
}

func (c *countingStore) count(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gets[key]
}

// TestLedgerManifestMissesAreNegativeCached: status-kind routes are exempt
// from the shared response cache, and get() only records an entry after a
// SUCCESSFUL read — so without a negative cache every anonymous request to
// /ledgers/<random>/<random>/x/HEAD.json costs exactly one bucket GET, and a
// stranger with a loop is billing the deployment one S3 request per packet.
// The decision "no readable public manifest here" is cached for the same 60s
// the positive answer is.
func TestLedgerManifestMissesAreNegativeCached(t *testing.T) {
	st := newCountingStore(release.NewDirStore(t.TempDir()))
	h := newStatusHandler(st)
	h.ttl = 50 * time.Millisecond
	fakeNow := time.Now()
	h.now = func() time.Time { return fakeNow }

	key := ledger.ManifestKey("nope", "nothing")
	for i := range 5 {
		if rr := getStatus(t, h, "/ledgers/nope/nothing/carbon/HEAD.json"); rr.Code != http.StatusNotFound {
			t.Fatalf("probe %d = %d, want 404", i, rr.Code)
		}
	}
	if got := st.count(key); got != 1 {
		t.Fatalf("%s was read %d times for 5 probes, want 1 (the miss must be cached)", key, got)
	}

	// Different objects under the SAME app share the one decision — the
	// gate is the app's manifest, so walking an app's key space is not a way
	// around it.
	for _, p := range []string{
		"/ledgers/nope/nothing/ledgers.json",
		"/ledgers/nope/nothing/carbon/entries/20260101T000000Z-000000000000.json",
		"/ledgers/nope/nothing/carbon/blobs/" + ledger.SHA256Hex([]byte("x")),
	} {
		if rr := getStatus(t, h, p); rr.Code != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", p, rr.Code)
		}
	}
	if got := st.count(key); got != 1 {
		t.Fatalf("%s was read %d times, want still 1", key, got)
	}

	// Past the TTL the decision is re-taken — publishing an app takes effect
	// within one tick, exactly like the positive cache's staleness bound.
	fakeNow = fakeNow.Add(51 * time.Millisecond)
	if rr := getStatus(t, h, "/ledgers/nope/nothing/carbon/HEAD.json"); rr.Code != http.StatusNotFound {
		t.Fatalf("post-TTL probe = %d, want 404", rr.Code)
	}
	if got := st.count(key); got != 2 {
		t.Fatalf("%s read %d times after the TTL expired, want 2", key, got)
	}

	// A non-public app is the same cached decision: the manifest read that
	// answered it is itself cached, so neither costs a second GET.
	seedLedger(t, st, false)
	pkey := ledger.ManifestKey("bab", "platform")
	before := st.count(pkey)
	for range 3 {
		if rr := getStatus(t, h, "/ledgers/bab/platform/carbon/HEAD.json"); rr.Code != http.StatusNotFound {
			t.Fatalf("private app = %d, want 404", rr.Code)
		}
	}
	if got := st.count(pkey) - before; got > 1 {
		t.Fatalf("a private app cost %d manifest reads for 3 probes, want at most 1", got)
	}
}

// flakyStore fails every read while armed, with an error that is NOT
// not-found — a bucket blip, a throttle, an expired credential — the class of
// failure that resolves on its own.
type flakyStore struct {
	release.Store
	mu     sync.Mutex
	broken bool
}

func (f *flakyStore) breakIt(b bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.broken = b
}

func (f *flakyStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	f.mu.Lock()
	broken := f.broken
	f.mu.Unlock()
	if broken {
		return nil, "", errors.New("Throttling: slow down")
	}
	return f.Store.Get(ctx, key)
}

// TestLedgerTransientStoreErrorIsNotNegativeCached: the negative cache exists
// to make PROBING cheap to refuse, and a probe's manifest is not-found. A
// transient store error is a different thing entirely: caching it would pin a
// public app dark for the full TTL because the bucket hiccuped once while the
// cache happened to be cold — the exact dishonesty the positive cache's
// stale-on-error half exists to avoid, reintroduced from the other side. The
// blipped request still 404s (fail-closed: nothing readable said public), but
// the decision is not remembered, so the next request retries.
func TestLedgerTransientStoreErrorIsNotNegativeCached(t *testing.T) {
	base := release.NewDirStore(t.TempDir())
	st := &flakyStore{Store: base}
	seedLedger(t, base, true)
	h := newStatusHandler(st)

	// Cold cache + broken store: 404, because nothing readable says public.
	st.breakIt(true)
	if rr := getStatus(t, h, "/ledgers/bab/platform/carbon/HEAD.json"); rr.Code != http.StatusNotFound {
		t.Fatalf("during the blip = %d, want 404", rr.Code)
	}
	h.mu.Lock()
	n := len(h.misses)
	h.mu.Unlock()
	if n != 0 {
		t.Fatalf("a transient store error stamped %d negative-cache entries, want 0", n)
	}

	// The store recovers well inside the 60s TTL: the very next request must
	// serve, not sit behind a cached refusal.
	st.breakIt(false)
	if rr := getStatus(t, h, "/ledgers/bab/platform/carbon/HEAD.json"); rr.Code != http.StatusOK {
		t.Fatalf("after the store recovered = %d, want 200 (the blip must not be negatively cached)", rr.Code)
	}
}

// TestLedgerMissCacheIsBounded: the attacker picks the account and app path
// segments, so the set of distinct manifest keys a prober can name is
// unbounded — a negative cache that grew with it would be the memory
// exhaustion the immutable classes are deliberately uncached to avoid,
// reintroduced through the back door.
func TestLedgerMissCacheIsBounded(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	h := newStatusHandler(st)
	for i := range statusMissCacheMax * 3 {
		p := fmt.Sprintf("/ledgers/acct%d/app%d/carbon/HEAD.json", i, i)
		if rr := getStatus(t, h, p); rr.Code != http.StatusNotFound {
			t.Fatalf("probe %d = %d, want 404", i, rr.Code)
		}
	}
	h.mu.Lock()
	n := len(h.misses)
	h.mu.Unlock()
	if n > statusMissCacheMax {
		t.Fatalf("negative cache holds %d entries, over the %d bound", n, statusMissCacheMax)
	}
	// The positive cache is untouched by any of it: nothing was ever read.
	if keys := cacheKeys(h); len(keys) != 0 {
		t.Fatalf("probing populated the positive cache: %v", keys)
	}
}

// TestLedgerServingStaleManifestHonored pins the interaction with get()'s
// stale-on-error half: the manifest is just another cached object, so once a
// public manifest has been read, a store outage keeps the already-cached
// objects serving (the alternative — 404ing a public ledger because the
// bucket blipped — is the same dishonesty the status page's cache exists to
// avoid). An object that was never cached still 404s: stale caching, not
// fabrication.
func TestLedgerServingStaleManifestHonored(t *testing.T) {
	dir := t.TempDir()
	st := release.NewDirStore(dir)
	entryKey, _ := seedLedger(t, st, true)
	h := newStatusHandler(st)
	h.ttl = 20 * time.Millisecond
	fakeNow := time.Now()
	h.now = func() time.Time { return fakeNow }

	first := getStatus(t, h, "/ledgers/bab/platform/carbon/HEAD.json")
	if first.Code != http.StatusOK {
		t.Fatalf("first fetch = %d, want 200", first.Code)
	}

	// Break the store entirely and age both cached objects past the TTL.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("break store: %v", err)
	}
	fakeNow = fakeNow.Add(21 * time.Millisecond)

	stale := getStatus(t, h, "/ledgers/bab/platform/carbon/HEAD.json")
	if stale.Code != http.StatusOK || stale.Body.String() != first.Body.String() {
		t.Fatalf("stale fetch = %d %q, want 200 %q", stale.Code, stale.Body.String(), first.Body.String())
	}

	// The entry was never cached: a stale-but-public manifest does not
	// conjure a body for it.
	if rr := getStatus(t, h, "/"+entryKey); rr.Code != http.StatusNotFound {
		t.Errorf("uncached entry during outage = %d, want 404", rr.Code)
	}
}

// statusEdgeWithCache wires a full Edge (Host dispatch, shared response
// cache) in front of one status route — testEdgeWithStore's shape, but
// returning the *Edge so a test can look inside e.cache.
func statusEdgeWithCache(t *testing.T) (release.Store, *Edge) {
	t.Helper()
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "status.test", Kind: "status", Status: "ready"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	store := release.NewDirStore(filepath.Join(t.TempDir(), "store"))
	_, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	pub, err := release.ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatalf("parse public key: %v", err)
	}
	e.EnableStatic(store, pub, filepath.Join(t.TempDir(), "cache"))
	e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
	if err := e.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	return store, e
}

// TestStatusResponsesNeverEnterSharedCache: the shared response cache is
// process-global and shared across every host, and a public ledger chain is
// unbounded in length — so a stranger walking one must not be able to admit
// (and thereby evict) anything in it. An evicted entry for a hibernating
// route is a wake that the cache existed to prevent. The client-facing
// immutable Cache-Control still goes out: browsers and CDNs do the caching.
func TestStatusResponsesNeverEnterSharedCache(t *testing.T) {
	store, e := statusEdgeWithCache(t)
	entryKey, blobSHA := seedLedger(t, store, true)
	if _, err := store.Put(context.Background(), "status/fleet.json", []byte(`{"ok":true}`), ""); err != nil {
		t.Fatalf("seed fleet: %v", err)
	}

	for _, path := range []string{
		"/" + entryKey,
		"/ledgers/bab/platform/carbon/blobs/" + blobSHA,
		"/ledgers/bab/platform/carbon/HEAD.json",
		"/ledgers/bab/platform/ledgers.json",
		"/fleet.json",
	} {
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest("GET", "http://status.test"+path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, rec.Code)
		}
		if _, ok := e.cache.get(CacheKey{Host: "status.test", Method: "GET", Path: path}); ok {
			t.Errorf("GET %s entered the shared edge response cache", path)
		}
	}

	// The header a client sees is unchanged — only the edge's own admission
	// is refused.
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("GET", "http://status.test/"+entryKey, nil))
	if cc := rec.Header().Get("Cache-Control"); cc != ledgerImmutableCacheControl {
		t.Errorf("entry Cache-Control = %q, want %q", cc, ledgerImmutableCacheControl)
	}
}

// seedPages writes what internal/status's PublishLedgers publishes: the one
// viewer shell every human-facing ledger path is served from, its stylesheet,
// and the pre-built discovery index. Distinct bodies, so a test can tell which
// object answered a request.
func seedPages(t *testing.T, st release.Store) {
	t.Helper()
	for key, body := range map[string]string{
		"status/ledgers.html":       "<!doctype html><title>ledgers</title>",
		"status/ledgers.css":        ".ledger { color: inherit }",
		"status/ledgers-index.json": `{"schema":1,"apps":[],"truncated":false}`,
	} {
		if _, err := st.Put(context.Background(), key, []byte(body), ""); err != nil {
			t.Fatalf("seed %s: %v", key, err)
		}
	}
}

const ledgerPageBody = "<!doctype html><title>ledgers</title>"

// TestLedgerDiscoveryPageServed: /ledgers (and /ledgers/, which path.Clean
// folds into it) is the discovery page — ungated, because it can only show
// what the publisher already decided to publish.
func TestLedgerDiscoveryPageServed(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	seedPages(t, st) // no manifests at all: the discovery page needs none
	h := newStatusHandler(st)

	for _, p := range []string{"/ledgers", "/ledgers/"} {
		rr := getStatus(t, h, p)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", p, rr.Code)
		}
		if rr.Body.String() != ledgerPageBody {
			t.Errorf("GET %s body = %q, want the viewer shell", p, rr.Body.String())
		}
		if ct := rr.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Errorf("GET %s Content-Type = %q, want text/html; charset=utf-8", p, ct)
		}
		if xcto := rr.Header().Get("X-Content-Type-Options"); xcto != "nosniff" {
			t.Errorf("GET %s X-Content-Type-Options = %q, want nosniff", p, xcto)
		}
	}
}

// TestLedgerDiscoveryIndexServed: /ledgers/index.json serves the PRE-BUILT
// status/ledgers-index.json — the edge never enumerates bucket prefixes per
// request. Missing (nothing published yet) is the same bare 404 as everything
// else on this branch, not the fleet page's 503.
func TestLedgerDiscoveryIndexServed(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	h := newStatusHandler(st)
	if rr := getStatus(t, h, "/ledgers/index.json"); rr.Code != http.StatusNotFound {
		t.Fatalf("unpublished index = %d, want 404", rr.Code)
	}

	seedPages(t, st)
	h = newStatusHandler(st)
	rr := getStatus(t, h, "/ledgers/index.json")
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /ledgers/index.json = %d, want 200", rr.Code)
	}
	if rr.Body.String() != `{"schema":1,"apps":[],"truncated":false}` {
		t.Errorf("index body = %q", rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("index Content-Type = %q, want application/json", ct)
	}
	if xcto := rr.Header().Get("X-Content-Type-Options"); xcto != "nosniff" {
		t.Errorf("index X-Content-Type-Options = %q, want nosniff", xcto)
	}
}

// TestLedgerAppPageGatedOnManifest: ruling 10 — a page URL must never be a
// cheaper existence oracle than the JSON one. The app page is served only for
// an app whose manifest reads, parses and says public:true; every other answer
// is the byte-identical bare 404 an absent app gets.
func TestLedgerAppPageGatedOnManifest(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	seedPages(t, st)
	seedLedger(t, st, true)
	h := newStatusHandler(st)

	for _, p := range []string{"/ledgers/bab/platform", "/ledgers/bab/platform/"} {
		rr := getStatus(t, h, p)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", p, rr.Code)
		}
		if rr.Body.String() != ledgerPageBody {
			t.Errorf("GET %s body = %q, want the viewer shell", p, rr.Body.String())
		}
		if ct := rr.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Errorf("GET %s Content-Type = %q", p, ct)
		}
	}

	// Private, and never-created, answer identically.
	private := release.NewDirStore(t.TempDir())
	seedPages(t, private)
	seedLedger(t, private, false)
	hp := newStatusHandler(private)
	got := getStatus(t, hp, "/ledgers/bab/platform")
	absent := getStatus(t, hp, "/ledgers/nope/nothing")
	if got.Code != http.StatusNotFound || absent.Code != http.StatusNotFound {
		t.Fatalf("private = %d, absent = %d, want both 404", got.Code, absent.Code)
	}
	if got.Body.String() != absent.Body.String() {
		t.Errorf("404 bodies differ: private %q vs absent %q", got.Body.String(), absent.Body.String())
	}
}

// TestLedgerChainPageGatedOnAllowlist: the chain page is gated on the same
// per-ledger allowlist the JSON objects are — an app that accrues a chain
// privately must not have its existence confirmed by a page route.
func TestLedgerChainPageGatedOnAllowlist(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	seedPages(t, st)
	seedLedger(t, st, true) // publishes "carbon" only
	appendTo(t, st, "iron")
	h := newStatusHandler(st)

	rr := getStatus(t, h, "/ledgers/bab/platform/carbon")
	if rr.Code != http.StatusOK || rr.Body.String() != ledgerPageBody {
		t.Fatalf("published chain page = %d %q, want 200 shell", rr.Code, rr.Body.String())
	}
	absent := getStatus(t, h, "/ledgers/nope/nothing/carbon")
	for _, p := range []string{
		"/ledgers/bab/platform/iron",   // exists, not on the allowlist
		"/ledgers/bab/platform/nosuch", // never written
	} {
		got := getStatus(t, h, p)
		if got.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, got.Code)
			continue
		}
		if got.Body.String() != absent.Body.String() {
			t.Errorf("GET %s 404 body %q differs from an absent app's %q", p, got.Body.String(), absent.Body.String())
		}
	}
}

// TestLedgerChainPageRejectsInvalidName: the third segment is a ledger name,
// and only ledger.ValidName's shape reaches the page — which is also what
// keeps dotted names (ledgers.json, notes.txt) on the object branch's side of
// the dispatch.
func TestLedgerChainPageRejectsInvalidName(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	seedPages(t, st)
	seedLedger(t, st, true)
	h := newStatusHandler(st)
	for _, p := range []string{
		"/ledgers/bab/platform/Carbon",
		"/ledgers/bab/platform/car_bon",
		"/ledgers/bab/platform/-carbon",
		"/ledgers/bab/platform/notes.txt",
		"/ledgers/bab/platform/carbon!",
	} {
		if rr := getStatus(t, h, p); rr.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404 (not a valid ledger name)", p, rr.Code)
		}
	}
}

// TestLedgerAccountLevelPathIs404: there is no account-level page. Serving one
// would confirm an account exists before any manifest has been consulted —
// the one gate-free position in the path space.
func TestLedgerAccountLevelPathIs404(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	seedPages(t, st)
	seedLedger(t, st, true) // bab/platform IS public
	h := newStatusHandler(st)

	real := getStatus(t, h, "/ledgers/bab")
	fake := getStatus(t, h, "/ledgers/zzzz")
	if real.Code != http.StatusNotFound || fake.Code != http.StatusNotFound {
		t.Fatalf("account level: real = %d, fake = %d, want both 404", real.Code, fake.Code)
	}
	if real.Body.String() != fake.Body.String() {
		t.Errorf("account-level 404s differ: %q vs %q", real.Body.String(), fake.Body.String())
	}
}

// TestLedgerObjectsStillServedUnchanged: adding page shapes must not change
// what the object shapes serve — in particular ledgers.json stays the app's
// JSON index and does not become a page for a ledger called "ledgers.json".
func TestLedgerObjectsStillServedUnchanged(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	seedPages(t, st)
	entryKey, blobSHA := seedLedger(t, st, true)
	h := newStatusHandler(st)

	for path, want := range map[string][2]string{
		"/ledgers/bab/platform/ledgers.json":            {"application/json", ""},
		"/ledgers/bab/platform/carbon/HEAD.json":        {"application/json", ""},
		"/" + entryKey:                                  {"application/json", ledgerImmutableCacheControl},
		"/ledgers/bab/platform/carbon/blobs/" + blobSHA: {"application/octet-stream", ledgerImmutableCacheControl},
	} {
		rr := getStatus(t, h, path)
		if rr.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", path, rr.Code)
			continue
		}
		if rr.Body.String() == ledgerPageBody {
			t.Errorf("GET %s served the page shell, want the object", path)
		}
		if ct := rr.Header().Get("Content-Type"); ct != want[0] {
			t.Errorf("GET %s Content-Type = %q, want %q", path, ct, want[0])
		}
		if cc := rr.Header().Get("Cache-Control"); cc != want[1] {
			t.Errorf("GET %s Cache-Control = %q, want %q", path, cc, want[1])
		}
	}
}

// TestLedgerPagesCarryNoImmutableCacheControl: pages are the MUTABLE class —
// republished on every 5-minute pass — so the 60s server-side TTL owns their
// freshness, exactly like HEAD.json. A year-long immutable header on a page
// would strand readers on an old viewer with no way to invalidate it.
func TestLedgerPagesCarryNoImmutableCacheControl(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	seedPages(t, st)
	seedLedger(t, st, true)
	h := newStatusHandler(st)
	for _, p := range []string{
		"/ledgers",
		"/ledgers/index.json",
		"/ledgers/bab/platform",
		"/ledgers/bab/platform/carbon",
		"/ledgers.css",
	} {
		rr := getStatus(t, h, p)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", p, rr.Code)
		}
		if cc := rr.Header().Get("Cache-Control"); cc != "" {
			t.Errorf("GET %s Cache-Control = %q, want none", p, cc)
		}
	}
}

// TestLedgerPageProbeUsesNegativeCache: the page gate goes through the SAME
// missFresh/markMiss path the JSON gate does, so probing page URLs at made-up
// apps costs at most one bucket GET per app per TTL. Otherwise the pages would
// be a cheaper oracle than the objects they are gated beside — and the page
// asset must not be read at all for an app that never passes the gate.
func TestLedgerPageProbeUsesNegativeCache(t *testing.T) {
	base := release.NewDirStore(t.TempDir())
	seedPages(t, base)
	st := newCountingStore(base)
	h := newStatusHandler(st)
	h.ttl = 50 * time.Millisecond
	fakeNow := time.Now()
	h.now = func() time.Time { return fakeNow }

	key := ledger.ManifestKey("nope", "nothing")
	for i := range 5 {
		for _, p := range []string{"/ledgers/nope/nothing", "/ledgers/nope/nothing/carbon"} {
			if rr := getStatus(t, h, p); rr.Code != http.StatusNotFound {
				t.Fatalf("probe %d %s = %d, want 404", i, p, rr.Code)
			}
		}
	}
	if got := st.count(key); got != 1 {
		t.Fatalf("%s read %d times for 10 page probes, want 1 (the miss must be cached)", key, got)
	}
	if got := st.count("status/ledgers.html"); got != 0 {
		t.Fatalf("the page asset was read %d times for gated-out probes, want 0", got)
	}

	fakeNow = fakeNow.Add(51 * time.Millisecond)
	if rr := getStatus(t, h, "/ledgers/nope/nothing"); rr.Code != http.StatusNotFound {
		t.Fatalf("post-TTL page probe = %d, want 404", rr.Code)
	}
	if got := st.count(key); got != 2 {
		t.Fatalf("%s read %d times after the TTL expired, want 2", key, got)
	}
}

// TestLedgerPageAssetReadOncePerTTLAcrossApps: every human-facing ledger path
// is served from ONE bucket key, so N apps' pages cost one cached asset read
// per TTL, not one per app. This is the whole reason the shell is routed
// client-side (design decision 2).
func TestLedgerPageAssetReadOncePerTTLAcrossApps(t *testing.T) {
	base := release.NewDirStore(t.TempDir())
	seedPages(t, base)
	ctx := context.Background()
	for _, app := range []string{"platform", "kass", "keymail"} {
		if err := ledger.WriteManifest(ctx, base, "bab", app,
			ledger.Manifest{Public: true, Ledgers: []string{"carbon"}, Title: app}); err != nil {
			t.Fatalf("manifest %s: %v", app, err)
		}
	}
	st := newCountingStore(base)
	h := newStatusHandler(st)
	h.ttl = 50 * time.Millisecond
	fakeNow := time.Now()
	h.now = func() time.Time { return fakeNow }

	for _, p := range []string{
		"/ledgers",
		"/ledgers/bab/platform",
		"/ledgers/bab/platform/carbon",
		"/ledgers/bab/kass",
		"/ledgers/bab/kass/carbon",
		"/ledgers/bab/keymail",
	} {
		if rr := getStatus(t, h, p); rr.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", p, rr.Code)
		}
	}
	if got := st.count("status/ledgers.html"); got != 1 {
		t.Fatalf("status/ledgers.html read %d times for 6 page requests, want 1", got)
	}

	fakeNow = fakeNow.Add(51 * time.Millisecond)
	if rr := getStatus(t, h, "/ledgers/bab/platform"); rr.Code != http.StatusOK {
		t.Fatalf("post-TTL page = %d, want 200", rr.Code)
	}
	if got := st.count("status/ledgers.html"); got != 2 {
		t.Fatalf("status/ledgers.html read %d times after the TTL expired, want 2", got)
	}
}

// TestLedgerCSSRouteServed: the viewer's stylesheet is a fixed status route
// (/ledgers.css), a DIFFERENT path from the /ledgers/ prefix — no ambiguity,
// and no manifest gate, because it is the publisher's own asset.
func TestLedgerCSSRouteServed(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	seedPages(t, st)
	rr := getStatus(t, newStatusHandler(st), "/ledgers.css")
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /ledgers.css = %d, want 200", rr.Code)
	}
	if rr.Body.String() != ".ledger { color: inherit }" {
		t.Errorf("css body = %q", rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); ct != "text/css; charset=utf-8" {
		t.Errorf("css Content-Type = %q, want text/css; charset=utf-8", ct)
	}
}

// TestLedgerPageTraversalStillRefused: page shapes serve a FIXED key
// (status/ledgers.html), never one built from the request path — so no
// traversal through a page-shaped URL can reach another object. Asserted with
// real neighbouring objects seeded, so a leak would show up as their bytes.
func TestLedgerPageTraversalStillRefused(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	seedPages(t, st)
	seedLedger(t, st, true)
	ctx := context.Background()
	for key, body := range map[string]string{
		"status/index.html":             "FLEET PAGE",
		"apps/bab/platform/config.json": `{"secret":true}`,
	} {
		if _, err := st.Put(ctx, key, []byte(body), ""); err != nil {
			t.Fatalf("seed %s: %v", key, err)
		}
	}
	h := newStatusHandler(st)

	for _, p := range []string{
		"/ledgers/bab/platform/%2e%2e/%2e%2e/status/index.html",
		"/ledgers/bab/platform/carbon/%2e%2e/%2e%2e/%2e%2e/apps/bab/platform/config.json",
		"/ledgers/bab/platform/../../../apps/bab/platform/config.json",
		"/ledgers/bab/platform/carbon/../../../status",
		"/ledgers/../status/index.html",
	} {
		rr := getStatus(t, h, p)
		body := rr.Body.String()
		if body == "FLEET PAGE" || body == `{"secret":true}` {
			t.Errorf("GET %s = %d %q — escaped to a foreign key", p, rr.Code, body)
		}
	}
}

// TestLedgerBranchLeavesFleetRoutesAlone: the /ledgers/ prefix branch must
// not intercept the three fleet paths, which keep their own 503-when-nothing-
// cached contract.
func TestLedgerBranchLeavesFleetRoutesAlone(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	seedLedger(t, st, true)
	h := newStatusHandler(st)
	for _, path := range []string{"/", "/fleet.json", "/status.css"} {
		if rr := getStatus(t, h, path); rr.Code != http.StatusServiceUnavailable {
			t.Errorf("GET %s = %d, want 503 (nothing published)", path, rr.Code)
		}
	}
	if _, err := st.Put(context.Background(), "status/fleet.json", []byte(`{"ok":true}`), ""); err != nil {
		t.Fatalf("seed fleet: %v", err)
	}
	rr := getStatus(t, h, "/fleet.json")
	if rr.Code != http.StatusOK || rr.Body.String() != `{"ok":true}` {
		t.Errorf("GET /fleet.json = %d %q, want 200 fleet body", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("GET /fleet.json Content-Type = %q", ct)
	}
}
