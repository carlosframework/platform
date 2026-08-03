package status_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/ledger"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// ---- Plan 2 Task 4: the discovery index + the ledger page publisher --------

// memStore is an in-memory release.Store that RECORDS which listing door each
// call went through. Two things the DirStore can't give this file: the
// counting test's evidence that BuildLedgerIndex never flat-lists
// "ledgers/" (the whole bounded-work rule), and a thousand-app bucket built
// in microseconds for the cap tests.
type memStore struct {
	mu        sync.Mutex
	objs      map[string][]byte
	listCalls []string // every List prefix, in order
	dirCalls  []string // every ListDirs prefix, in order
	putCalls  []string // every Put key, in order
	gets      int      // how many Gets the caller spent (the work the caps bound)
}

func newMemStore() *memStore { return &memStore{objs: map[string][]byte{}} }

func (m *memStore) put(key string, body []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objs[key] = body
}

func (m *memStore) Get(_ context.Context, key string) ([]byte, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gets++
	body, ok := m.objs[key]
	if !ok {
		return nil, "", fmt.Errorf("get %s: %w", key, os.ErrNotExist)
	}
	return body, fmt.Sprintf("etag-%d", len(body)), nil
}

func (m *memStore) Put(_ context.Context, key string, body []byte, _ string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.putCalls = append(m.putCalls, key)
	m.objs[key] = body
	return fmt.Sprintf("etag-%d", len(body)), nil
}

func (m *memStore) List(_ context.Context, prefix string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.listCalls = append(m.listCalls, prefix)
	var out []string
	for k := range m.objs {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (m *memStore) ListDirs(_ context.Context, prefix string) ([]string, error) {
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dirCalls = append(m.dirCalls, prefix)
	seen := map[string]bool{}
	for k := range m.objs {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		rest := strings.TrimPrefix(k, prefix)
		i := strings.Index(rest, "/")
		if i < 0 {
			continue // an object at this level, not a child prefix
		}
		seen[prefix+rest[:i]+"/"] = true
	}
	out := make([]string, 0, len(seen))
	for d := range seen {
		out = append(out, d)
	}
	sort.Strings(out)
	return out, nil
}

func (m *memStore) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objs, key)
	return nil
}

// seedApp writes one app's manifest into the store, exactly as the console's
// publish door would have.
func seedApp(t *testing.T, m *memStore, sqid, app string, public bool, title string, ledgers ...string) {
	t.Helper()
	body, err := json.Marshal(ledger.Manifest{
		Schema:  ledger.Schema,
		Public:  public,
		Ledgers: ledgers,
		Title:   title,
	})
	if err != nil {
		t.Fatal(err)
	}
	m.put(ledger.ManifestKey(sqid, app), body)
}

// captureLog redirects the standard logger for one test and returns a func
// giving whatever was written — the cap and skip rules are "never silent",
// which is only testable by reading the log.
func captureLog(t *testing.T) func() string {
	t.Helper()
	var sb strings.Builder
	flags := log.Flags()
	out := log.Writer()
	log.SetOutput(&sb)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(out)
		log.SetFlags(flags)
	})
	return sb.String
}

// TestBuildLedgerIndexListsOnlyPublicApps: the index is a PUBLICATION list.
// An app whose manifest says public:false, and an app directory with no
// manifest at all (chains accrued privately — the console writes them
// whether or not anything is published), are both simply absent. Same
// fail-closed rule the edge applies per request, applied once at build time.
func TestBuildLedgerIndexListsOnlyPublicApps(t *testing.T) {
	m := newMemStore()
	seedApp(t, m, "bab", "platform", true, "CARLOS", "roadmap")
	seedApp(t, m, "bab", "secretapp", false, "Secret", "roadmap")
	// An app directory with chains but no manifest at all.
	m.put("ledgers/bab/nomanifest/roadmap/HEAD.json", []byte(`{"schema":1}`))

	ix, err := status.BuildLedgerIndex(context.Background(), m, time.Unix(1000, 0), "")
	if err != nil {
		t.Fatalf("BuildLedgerIndex: %v", err)
	}
	if len(ix.Apps) != 1 || ix.Apps[0].App != "platform" {
		t.Fatalf("apps = %+v, want only bab/platform", ix.Apps)
	}
	blob, err := json.Marshal(ix)
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{"secretapp", "nomanifest"} {
		if strings.Contains(string(blob), needle) {
			t.Errorf("published index names %q: %s", needle, blob)
		}
	}
	if ix.Truncated {
		t.Error("truncated = true with three apps in the bucket")
	}
	if ix.Schema != 1 {
		t.Errorf("schema = %d, want 1", ix.Schema)
	}
	if !ix.GeneratedAt.Equal(time.Unix(1000, 0)) {
		t.Errorf("generated_at = %v, want the now passed in", ix.GeneratedAt)
	}
}

// TestBuildLedgerIndexUsesManifestAllowlist: the app row carries the
// manifest's own Ledgers array VERBATIM — the index never re-derives the
// published set by listing chain directories, because a directory that
// exists is not the same claim as a ledger the app published.
func TestBuildLedgerIndexUsesManifestAllowlist(t *testing.T) {
	m := newMemStore()
	seedApp(t, m, "bab", "platform", true, "CARLOS platform", "roadmap", "milestones")
	// A chain directory that the manifest does NOT name: present in the
	// bucket, absent from the index.
	m.put("ledgers/bab/platform/carbon/HEAD.json", []byte(`{"schema":1}`))

	ix, err := status.BuildLedgerIndex(context.Background(), m, time.Unix(1000, 0), "")
	if err != nil {
		t.Fatalf("BuildLedgerIndex: %v", err)
	}
	if len(ix.Apps) != 1 {
		t.Fatalf("apps = %+v, want one", ix.Apps)
	}
	got := ix.Apps[0]
	want := status.LedgerApp{
		Account: "bab",
		App:     "platform",
		Title:   "CARLOS platform",
		Ledgers: []string{"roadmap", "milestones"}, // manifest order, not sorted
		Path:    "/ledgers/bab/platform/",
	}
	if got.Account != want.Account || got.App != want.App || got.Title != want.Title || got.Path != want.Path {
		t.Errorf("app row = %+v, want %+v", got, want)
	}
	if strings.Join(got.Ledgers, ",") != strings.Join(want.Ledgers, ",") {
		t.Errorf("ledgers = %v, want the manifest's array verbatim %v", got.Ledgers, want.Ledgers)
	}
}

// TestBuildLedgerIndexEmptyAllowlistPublishesAnArray: an app that is public
// but has published nothing yet still gets a row (its page says so), and
// "ledgers" is an empty ARRAY, never JSON null — the page indexes it
// without a null guard.
func TestBuildLedgerIndexEmptyAllowlistPublishesAnArray(t *testing.T) {
	m := newMemStore()
	seedApp(t, m, "bab", "platform", true, "")

	ix, err := status.BuildLedgerIndex(context.Background(), m, time.Unix(1000, 0), "")
	if err != nil {
		t.Fatalf("BuildLedgerIndex: %v", err)
	}
	if len(ix.Apps) != 1 {
		t.Fatalf("apps = %+v, want one", ix.Apps)
	}
	body, err := json.Marshal(ix)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"ledgers":[]`) {
		t.Errorf("empty allowlist must publish as [], got %s", body)
	}
}

// TestBuildLedgerIndexSkipsUnreadableManifest is loadBoxes' rule pointed at
// the ledger tree: one app's corrupt write must never take the whole
// discovery index down, and the skip is LOGGED rather than silent.
func TestBuildLedgerIndexSkipsUnreadableManifest(t *testing.T) {
	logs := captureLog(t)
	m := newMemStore()
	seedApp(t, m, "bab", "good", true, "Good", "roadmap")
	m.put(ledger.ManifestKey("bab", "bad"), []byte("{not json"))

	ix, err := status.BuildLedgerIndex(context.Background(), m, time.Unix(1000, 0), "")
	if err != nil {
		t.Fatalf("a corrupt manifest must not fail the build: %v", err)
	}
	if len(ix.Apps) != 1 || ix.Apps[0].App != "good" {
		t.Fatalf("apps = %+v, want only the good app", ix.Apps)
	}
	if !strings.Contains(logs(), "bad") {
		t.Errorf("the skip must be logged, naming the app; log was %q", logs())
	}
}

// TestBuildLedgerIndexIsDeterministic: two builds over the same bucket must
// produce byte-identical JSON (modulo generated_at), sorted by (account,
// app) — the object is republished every 5 minutes and an unstable order
// would churn the edge's cache and any diff an operator tries to read.
func TestBuildLedgerIndexIsDeterministic(t *testing.T) {
	m := newMemStore()
	for _, row := range [][2]string{
		{"zeta", "web"}, {"bab", "platform"}, {"bab", "console"}, {"alpha", "zzz"}, {"alpha", "aaa"},
	} {
		seedApp(t, m, row[0], row[1], true, "", "roadmap")
	}

	now := time.Unix(1000, 0)
	first, err := status.BuildLedgerIndex(context.Background(), m, now, "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := status.BuildLedgerIndex(context.Background(), m, now, "")
	if err != nil {
		t.Fatal(err)
	}
	a, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Errorf("two builds differ:\n%s\n%s", a, b)
	}

	var order []string
	for _, app := range first.Apps {
		order = append(order, app.Account+"/"+app.App)
	}
	want := []string{"alpha/aaa", "alpha/zzz", "bab/console", "bab/platform", "zeta/web"}
	if strings.Join(order, " ") != strings.Join(want, " ") {
		t.Errorf("order = %v, want sorted by (account, app) %v", order, want)
	}
}

// TestBuildLedgerIndexTruncatesLoudly: every cap announces itself twice — in
// the published JSON (truncated:true, so a reader knows the list is partial)
// and in the log (naming the cap, so an operator knows which one to raise).
// Silent truncation would publish a shorter list that looks complete.
func TestBuildLedgerIndexTruncatesLoudly(t *testing.T) {
	cases := []struct {
		name     string
		accounts int
		perAcct  int
		public   bool
		cap      string
	}{
		{"accounts", 600, 1, true, "512"},
		{"apps per account", 1, 300, true, "256"},
		{"apps overall", 5, 256, true, "1024"},
		// The overall cap is a WORK cap: it counts apps EXAMINED (one
		// manifest Get each), not rows published. Apps that accrue
		// privately — no manifest, or public:false — are the expected
		// shape in a tenant bucket, and each one still costs a Get, so a
		// cap that only counted published rows would let a tick do
		// maxIndexAccounts x maxIndexAppsPerAccount = 131,072 Gets while
		// reporting nothing truncated.
		{"private apps still cost work", 5, 256, false, "1024"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			logs := captureLog(t)
			m := newMemStore()
			for a := range c.accounts {
				for p := range c.perAcct {
					seedApp(t, m, fmt.Sprintf("acct%04d", a), fmt.Sprintf("app%04d", p), c.public, "", "roadmap")
				}
			}
			ix, err := status.BuildLedgerIndex(context.Background(), m, time.Unix(1000, 0), "")
			if err != nil {
				t.Fatal(err)
			}
			if !ix.Truncated {
				t.Errorf("truncated = false with %d accounts x %d apps", c.accounts, c.perAcct)
			}
			if len(ix.Apps) > 1024 {
				t.Errorf("apps = %d, want at most the overall cap 1024", len(ix.Apps))
			}
			if !strings.Contains(logs(), c.cap) {
				t.Errorf("the cap must be named in the log; log was %q", logs())
			}
			// The bound that actually matters is WORK, not rows: one manifest
			// Get per app examined, capped at maxIndexApps however few of
			// those apps turn out to be public.
			if m.gets > 1024 {
				t.Errorf("manifest Gets = %d, want at most the maxIndexApps=1024 work cap", m.gets)
			}
		})
	}
}

// TestBuildLedgerIndexNeverFlatListsLedgersPrefix is the bounded-work
// tripwire. A flat List("ledgers/") returns every entry and blob of every
// chain in the deployment — on a bucket with a busy ledger that is the one
// call that turns a 5-minute tick into an incident. The index is built with
// the delimiter-aware door only.
func TestBuildLedgerIndexNeverFlatListsLedgersPrefix(t *testing.T) {
	m := newMemStore()
	seedApp(t, m, "bab", "platform", true, "", "roadmap")
	for i := range 50 {
		m.put(fmt.Sprintf("ledgers/bab/platform/roadmap/entries/2026080%d.json", i%10), []byte(`{}`))
	}

	if _, err := status.BuildLedgerIndex(context.Background(), m, time.Unix(1000, 0), ""); err != nil {
		t.Fatal(err)
	}
	for _, p := range m.listCalls {
		if strings.HasPrefix(p, "ledgers") || p == "" {
			t.Errorf("BuildLedgerIndex flat-listed %q — ListDirs only", p)
		}
	}
	var sawRoot bool
	for _, p := range m.dirCalls {
		if p == "ledgers/" {
			sawRoot = true
		}
	}
	if !sawRoot {
		t.Errorf("ListDirs(%q) never called; dirCalls = %v", "ledgers/", m.dirCalls)
	}
}

// TestBuildLedgerIndexCarriesSelf: which app is THIS deployment's own is an
// operator decision (CARLOS_STATUS_LEDGER_APP), stamped into the index so
// the nav can render it — never hardcoded in an asset self-hosters ship.
func TestBuildLedgerIndexCarriesSelf(t *testing.T) {
	m := newMemStore()
	seedApp(t, m, "bab", "platform", true, "", "roadmap")

	ix, err := status.BuildLedgerIndex(context.Background(), m, time.Unix(1000, 0), "bab/platform")
	if err != nil {
		t.Fatal(err)
	}
	if ix.Self != "bab/platform" {
		t.Errorf("self = %q, want %q", ix.Self, "bab/platform")
	}

	unset, err := status.BuildLedgerIndex(context.Background(), m, time.Unix(1000, 0), "")
	if err != nil {
		t.Fatal(err)
	}
	if unset.Self != "" {
		t.Errorf("self = %q with no operator setting, want empty", unset.Self)
	}
	body, err := json.Marshal(unset)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), `"self"`) {
		t.Errorf("unset self must be omitted, got %s", body)
	}
}

// TestPublishLedgersWritesPagesAndIndex: the viewer and its data, assets
// first and index last — the same styles-before-data order PublishFleet
// uses, so a reader who fetches the index the instant after a publish can
// never load a page whose markup or stylesheet hasn't landed.
func TestPublishLedgersWritesPagesAndIndex(t *testing.T) {
	s := teststore(t)
	ctx := context.Background()
	ix, err := status.BuildLedgerIndex(ctx, s, time.Unix(1000, 0), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := status.PublishLedgers(ctx, s, ix); err != nil {
		t.Fatalf("PublishLedgers: %v", err)
	}

	for _, key := range []string{"status/ledgers.css", "status/ledgers.html", "status/ledgers-index.json"} {
		body, _, err := s.Get(ctx, key)
		if err != nil {
			t.Errorf("%s not published: %v", key, err)
			continue
		}
		if len(body) == 0 {
			t.Errorf("%s published empty", key)
		}
	}

	// The same same-origin assertion index.html carries, over BOTH assets:
	// the ledger page renders arbitrary tenant payloads, so it must never be
	// able to reach off-origin for anything — and a stylesheet has its own
	// ways out (@import of a remote sheet, url() at another host), which is
	// exactly what Tasks 6-7 will be adding rules to.
	for _, asset := range []string{"status/ledgers.html", "status/ledgers.css"} {
		body, _, err := s.Get(ctx, asset)
		if err != nil {
			t.Fatal(err)
		}
		for _, banned := range []string{"http://", "https://", "<script src", `src="//`, `href="//`, `url(//`, "@import"} {
			if strings.Contains(string(body), banned) {
				t.Errorf("%s must be same-origin only; found %q", asset, banned)
			}
		}
	}

	body, _, err := s.Get(ctx, "status/ledgers-index.json")
	if err != nil {
		t.Fatal(err)
	}
	var round status.LedgerIndex
	if err := json.Unmarshal(body, &round); err != nil {
		t.Fatalf("published index does not parse: %v", err)
	}
	if round.Schema != 1 {
		t.Errorf("published schema = %d, want 1", round.Schema)
	}
}

// TestPublishLedgersRepublishesOverExistingKeys: every key is rewritten on
// each 5-minute tick, and release.Store's Put is CAS-only — a create-only
// Put would fail from the second tick onward. Same reason putOverwrite
// exists for the fleet objects.
func TestPublishLedgersRepublishesOverExistingKeys(t *testing.T) {
	s := teststore(t)
	ctx := context.Background()

	first := &status.LedgerIndex{Schema: 1, GeneratedAt: time.Unix(1000, 0), Apps: []status.LedgerApp{}}
	if err := status.PublishLedgers(ctx, s, first); err != nil {
		t.Fatalf("first PublishLedgers: %v", err)
	}
	second := &status.LedgerIndex{Schema: 1, GeneratedAt: time.Unix(2000, 0), Apps: []status.LedgerApp{}}
	if err := status.PublishLedgers(ctx, s, second); err != nil {
		t.Fatalf("second PublishLedgers (must overwrite, not conflict): %v", err)
	}

	body, _, err := s.Get(ctx, "status/ledgers-index.json")
	if err != nil {
		t.Fatal(err)
	}
	var round status.LedgerIndex
	if err := json.Unmarshal(body, &round); err != nil {
		t.Fatal(err)
	}
	if !round.GeneratedAt.Equal(second.GeneratedAt) {
		t.Errorf("stored index generated_at = %v, want the second publish's %v", round.GeneratedAt, second.GeneratedAt)
	}
}

// putRecorder records every key a Put touched, delegating everything else to
// the real store.
type putRecorder struct {
	release.Store
	keys []string
}

func (p *putRecorder) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	p.keys = append(p.keys, key)
	return p.Store.Put(ctx, key, body, ifMatch)
}

// TestPublishLedgersLeavesFleetKeysUntouched is this task's tripwire across
// the fleet pipeline: PublishLedgers is a SEPARATE publisher and must never
// be able to change what fleet.json (or the fleet viewer) contains. Checked
// twice — the fleet keys' etags are unchanged, and no Put during the ledger
// publish even named one.
func TestPublishLedgersLeavesFleetKeysUntouched(t *testing.T) {
	ctx := context.Background()
	base := teststore(t)

	fleet, err := status.BuildFleet(ctx, base, nil, time.Unix(500, 0), 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := status.PublishFleet(ctx, base, fleet); err != nil {
		t.Fatal(err)
	}

	fleetKeys := []string{"status/fleet.json", "status/index.html", "status/status.css"}
	before := map[string]string{}
	for _, k := range fleetKeys {
		_, etag, err := base.Get(ctx, k)
		if err != nil {
			t.Fatalf("Get %s: %v", k, err)
		}
		before[k] = etag
	}

	rec := &putRecorder{Store: base}
	ix, err := status.BuildLedgerIndex(ctx, rec, time.Unix(1000, 0), "bab/platform")
	if err != nil {
		t.Fatal(err)
	}
	if err := status.PublishLedgers(ctx, rec, ix); err != nil {
		t.Fatal(err)
	}

	for _, k := range fleetKeys {
		_, etag, err := base.Get(ctx, k)
		if err != nil {
			t.Fatalf("Get %s after ledger publish: %v", k, err)
		}
		if etag != before[k] {
			t.Errorf("%s etag changed across PublishLedgers: %s -> %s", k, before[k], etag)
		}
	}
	for _, k := range rec.keys {
		for _, fk := range fleetKeys {
			if k == fk {
				t.Errorf("PublishLedgers wrote a fleet key: %s", k)
			}
		}
	}
}

// TestDryRunPublishesLedgerPagesAndStaysClean: `carlos status -dry-run` is
// the self-hoster's "what would I publish?" check, so it must preview the
// ledger objects too — and the leak scan must still come back clean with
// them in the set.
func TestDryRunPublishesLedgerPagesAndStaysClean(t *testing.T) {
	dir := t.TempDir()
	var sb strings.Builder
	if err := status.DryRun(dir, &sb); err != nil {
		t.Fatalf("dry run: %v\n%s", err, sb.String())
	}
	out := sb.String()
	for _, key := range []string{"status/ledgers.css", "status/ledgers.html", "status/ledgers-index.json"} {
		if !strings.Contains(out, key) {
			t.Errorf("dry run did not preview %s:\n%s", key, out)
		}
	}
	if !strings.Contains(out, "dry-run: no leaks") {
		t.Errorf("dry run must still end clean:\n%s", out)
	}

	// And the objects really landed in the scratch directory, not just in
	// the transcript.
	s := release.NewDirStore(dir)
	if _, _, err := s.Get(context.Background(), "status/ledgers-index.json"); err != nil {
		t.Errorf("dry run did not write the index: %v", err)
	}
}

// errStore fails ListDirs at the ledgers/ root — the "the bucket itself is
// unreadable" case, which is a real error the caller must see rather than an
// empty index published over a good one.
type errStore struct {
	release.Store
}

func (e *errStore) ListDirs(context.Context, string) ([]string, error) {
	return nil, errors.New("boom")
}

func TestBuildLedgerIndexSurfacesRootListingError(t *testing.T) {
	if _, err := status.BuildLedgerIndex(context.Background(), &errStore{Store: newMemStore()}, time.Unix(1000, 0), ""); err == nil {
		t.Error("a failed root listing must be an error, not an empty index")
	}
}
