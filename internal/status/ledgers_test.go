package status_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/ledger"
	"github.com/carlosframework/platform/internal/ledger/contributors"
	"github.com/carlosframework/platform/internal/ledger/prompts"
	"github.com/carlosframework/platform/internal/ledger/prompts/control"
	"github.com/carlosframework/platform/internal/ledger/prompts/redact"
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

// ---- Plan 2 Task 6: the page shell's guards ------------------------------
//
// These are ASSET-GREP contract tests: they read the source of the shipped
// page assets and assert the properties that keep a page rendering arbitrary
// tenant JSON from becoming a gadget. The repo deliberately has no JavaScript
// test runner (plan, "Explicitly out of scope"), so the guards are enforced
// the way the fleet page's same-origin rule already is — by asserting the
// bytes, plus review. TestPublishedAssetsMatchEmbeddedBytes below is what
// makes that honest: the bytes greped here are the bytes published.

// readAsset reads one page asset from the package's own assets/ directory —
// the same files //go:embed ships, which TestPublishedAssetsMatchEmbeddedBytes
// pins.
func readAsset(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile("assets/" + name)
	if err != nil {
		t.Fatalf("read assets/%s: %v", name, err)
	}
	return string(body)
}

// bannedOffOrigin is the fleet page's ban list, verbatim (status_test.go's
// TestPublishWritesPageAssets), plus @import for the stylesheets: every way
// an asset could reach another host without ever spelling "http".
var bannedOffOrigin = []string{"http://", "https://", "<script src", `src="//`, `href="//`, `url(//`, "@import"}

// TestLedgerPageIsSameOrigin: the ledger viewer renders arbitrary tenant
// payloads, so it must never be able to reach off-origin for anything — not
// a script, not a stylesheet, not a font, not an image. The verify command
// and every URL the page shows are built from `location` at view time, which
// is why no http(s):// literal is needed anywhere in the file.
func TestLedgerPageIsSameOrigin(t *testing.T) {
	for _, name := range []string{"ledgers.html", "ledgers.css"} {
		src := readAsset(t, name)
		for _, banned := range bannedOffOrigin {
			if strings.Contains(src, banned) {
				t.Errorf("%s must be same-origin only; found %q", name, banned)
			}
		}
	}
}

// TestIndexPageStillSameOrigin re-runs the fleet page's own assertion over
// index.html after this task adds a nav element, a stylesheet link and a
// second inline script to it: the fleet page's privacy property is not
// something the ledger nav is allowed to spend (plan ruling 7 — the nav is
// duplicated inline precisely because <script src> stays banned here).
func TestIndexPageStillSameOrigin(t *testing.T) {
	src := readAsset(t, "index.html")
	for _, banned := range bannedOffOrigin {
		if banned == "@import" {
			continue // markup, not a stylesheet
		}
		if strings.Contains(src, banned) {
			t.Errorf("index.html must be same-origin only; found %q", banned)
		}
	}
}

// TestLedgerPageNeverUsesInnerHTML: every value on these pages comes from a
// tenant's ledger — entry payloads, writer names, titles, refs. They reach
// the DOM as TEXT NODES or not at all. This bans the whole family, not just
// innerHTML: the string-to-markup doors (outerHTML, insertAdjacentHTML,
// document.write, srcdoc), the string-to-code doors (eval, new Function,
// setTimeout with a string is unenforceable by grep but has no call site
// here), and setAttribute("href"/"src"), which would route around safeHref.
func TestLedgerPageNeverUsesInnerHTML(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	for _, banned := range []string{
		"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write",
		"eval(", "new Function", "srcdoc",
		`setAttribute("href"`, `setAttribute("src"`,
	} {
		if strings.Contains(src, banned) {
			t.Errorf("ledgers.html renders tenant content: %q must not appear", banned)
		}
	}
}

// TestLedgerPageHasExactlyOneFetchCallSite: one door out to the network,
// inside fetchJSON, which is where the same-origin path check lives. Two
// call sites would mean two places to keep that check, and the second one is
// always the one that forgets. The alternative transports are banned by name
// for the same reason.
func TestLedgerPageHasExactlyOneFetchCallSite(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	if got := strings.Count(src, "fetch("); got != 1 {
		t.Errorf("ledgers.html has %d fetch( call sites, want exactly 1 (inside fetchJSON)", got)
	}
	if !strings.Contains(src, "function fetchJSON(") {
		t.Fatal("ledgers.html must define fetchJSON — the single fetch call site")
	}
	if !within(src, "function fetchJSON(", "fetch(") {
		t.Error("the fetch( call site must be inside fetchJSON")
	}
	for _, banned := range []string{"XMLHttpRequest", "sendBeacon", "EventSource", "WebSocket", "import("} {
		if strings.Contains(src, banned) {
			t.Errorf("ledgers.html must have one network door only; found %q", banned)
		}
	}
	// The door itself: same-origin absolute paths under the ledger branch.
	// A path that doesn't start with "/" would be resolved against the
	// current page (wrong object at every depth); one starting with "//" is
	// another host entirely.
	body := funcBody(t, src, "function fetchJSON(")
	for _, needle := range []string{`charAt(0) !== "/"`, `charAt(1) === "/"`, "LEDGER_PATH_PREFIX"} {
		if !strings.Contains(body, needle) {
			t.Errorf("fetchJSON must refuse paths that are not same-origin absolute under the ledger branch; missing %q", needle)
		}
	}
	// And it must decide on the path it will ACTUALLY fetch. A raw-string
	// prefix check is not enough: the URL parser resolves percent-encoded
	// dot segments (%2e%2e, .%2e) and strips tab/CR/LF before the request
	// goes out, so bytes that look pinned can address another prefix by the
	// time they are a request. Normalise first, check the normalised
	// pathname, fetch that.
	for _, needle := range []string{"new URL(path", "u.origin", "u.pathname", "u.search", "u.hash"} {
		if !strings.Contains(body, needle) {
			t.Errorf("fetchJSON must normalise the path before deciding on it; missing %q", needle)
		}
	}
	if !strings.Contains(body, "fetch(u.pathname") {
		t.Error("fetchJSON must fetch the NORMALISED pathname — the thing it checked")
	}
}

// TestLedgerPagePinsChainKeys: the chain says where the next entry lives, and
// the chain is tenant content — so a key becomes a URL in exactly one place,
// and only after keyOK has pinned it to THIS ledger's entries/ (or blobs/)
// prefix, exactly as ledger.Walk pins its own walk server-side. Without this
// the page is a same-origin fetch gadget: a payload could aim the reader's
// browser at any key in the bucket the edge will serve.
func TestLedgerPagePinsChainKeys(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	if !strings.Contains(src, "function keyOK(") {
		t.Fatal("ledgers.html must define keyOK")
	}
	if !strings.Contains(src, "function pathForKey(") {
		t.Fatal("ledgers.html must define pathForKey — the one key-to-URL conversion")
	}
	if got := strings.Count(src, `"/" + key`); got != 1 {
		t.Errorf(`ledgers.html turns a key into a path %d times, want exactly 1 (inside pathForKey)`, got)
	}
	if !within(src, "function pathForKey(", `"/" + key`) {
		t.Error(`the "/" + key conversion must be inside pathForKey`)
	}
	if !strings.Contains(funcBody(t, src, "function pathForKey("), "keyOK(") {
		t.Error("pathForKey must refuse a key keyOK rejects")
	}
	body := funcBody(t, src, "function keyOK(")
	for _, needle := range []string{"entries/", "blobs/", "CHAIN_KEY_RE"} {
		if !strings.Contains(body, needle) {
			t.Errorf("keyOK must pin to the ledger's own prefixes; missing %q", needle)
		}
	}

	// The pin is ANCHORED and whole-string, not a substring test: a
	// prefix-only check passes on "…/entries/%2e%2e/x", which the URL parser
	// then resolves back out of the prefix. Lifted out of the asset and run
	// against the attack vectors here — the repo has no JavaScript runner
	// (plan, "Explicitly out of scope"), but the pattern is plain
	// RE2-compatible syntax, so Go can answer exactly the question the
	// browser will.
	re := assetRegexp(t, src, "CHAIN_KEY_RE")
	for _, ok := range []string{
		"ledgers/bab/platform/roadmap/entries/20260801T090000Z-022f0ab631a5.json",
		"ledgers/bab/platform/roadmap/blobs/" + strings.Repeat("a", 64),
	} {
		if !re.MatchString(ok) {
			t.Errorf("CHAIN_KEY_RE rejects a real chain key: %q", ok)
		}
	}
	for _, bad := range []string{
		"ledgers/bab/platform/roadmap/entries/%2e%2e/x.json",    // percent-encoded ".."
		"ledgers/bab/platform/roadmap/entries/.%2e/%2e./x.json", // the mixed spellings
		"ledgers/bab/platform/roadmap/entries/..",               // a bare dot segment
		"ledgers/bab/platform/roadmap/entries/.hidden.json",     // leading dot
		"ledgers/bab/platform/roadmap/entries/a\tb.json",        // tab: stripped before parsing
		"ledgers/bab/platform/roadmap/entries/a\nb.json",
		"ledgers/bab/platform/roadmap/entries/sub/dir.json",  // more than one tail segment
		"ledgers/bab/platform/roadmap/entries/a\\..\\b.json", // backslash
		"ledgers/bab/platform/roadmap/HEAD.json",             // not under entries/ or blobs/
		"status/fleet.json",                                  // not a chain key at all
		"/ledgers/bab/platform/roadmap/entries/x.json",       // already a path, not a key
	} {
		if re.MatchString(bad) {
			t.Errorf("CHAIN_KEY_RE accepts a key it must refuse: %q", bad)
		}
	}
	// A refused key is LOUD: the walk stops and says so. A silently skipped
	// entry would read as "the chain ends here", which is the one lie an
	// append-only log must never tell.
	if !strings.Contains(src, "chain leaves this ledger") {
		t.Error("a key outside the ledger must render the loud 'chain leaves this ledger' error")
	}
}

// TestLedgerPageSanitizesLinks: refs in a payload are tenant content, so an
// href is assigned in exactly one place — safeHref — which links only
// http(s) URLs and paths this page built itself, and renders everything else
// (javascript:, data:, a bare repo-relative path) as inert text.
func TestLedgerPageSanitizesLinks(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	if !strings.Contains(src, "function safeHref(") {
		t.Fatal("ledgers.html must define safeHref")
	}
	// Matched as a PATTERN, not as the string ".href =": "a.href=url" is the
	// same assignment with the spaces taken out, and a count that missed it
	// would be a guard that any reformat could walk through. The trailing
	// [^=] keeps a comparison (===, ==) from reading as an assignment.
	hrefAssign := regexp.MustCompile(`\.href\s*=[^=]`)
	found := hrefAssign.FindAllStringIndex(src, -1)
	if len(found) != 1 {
		t.Errorf("ledgers.html assigns .href %d times, want exactly 1 (inside safeHref)", len(found))
	}
	if len(found) == 1 && !withinAt(src, "function safeHref(", found[0][0]) {
		t.Error("the only .href assignment must be inside safeHref")
	}
	for _, banned := range []string{`["href"]`, `['href']`, "setAttribute('href'"} {
		if strings.Contains(src, banned) {
			t.Errorf("%q would route around safeHref", banned)
		}
	}
	body := funcBody(t, src, "function safeHref(")
	for _, needle := range []string{`"https:"`, `"http:"`, "protocol"} {
		if !strings.Contains(body, needle) {
			t.Errorf("safeHref must allowlist by protocol; missing %q", needle)
		}
	}
	if !strings.Contains(body, "createTextNode") {
		t.Error("safeHref must render a refused URL as inert text")
	}
}

// navSentinelStart / navSentinelEnd delimit the block both pages carry
// verbatim. The start line names the OTHER file (so a reader of either one
// is told where its twin is), so it is matched by prefix; everything after
// that line's newline up to the end sentinel must match byte for byte.
const (
	navSentinelStart = "// ---- nav block (keep byte-identical with assets/"
	navSentinelEnd   = "// ---- end nav block ----"
)

// TestNavBlockIdenticalInBothPages: the fleet page's same-origin rule bans
// <script src>, so the two pages share the nav by duplication (plan ruling
// 7). Duplication only stays safe if drift is caught, which is this test:
// the sentinel-delimited block is compared as bytes.
func TestNavBlockIdenticalInBothPages(t *testing.T) {
	fleet := navBlock(t, readAsset(t, "index.html"), "index.html")
	ledgers := navBlock(t, readAsset(t, "ledgers.html"), "ledgers.html")
	if fleet != ledgers {
		t.Errorf("nav block has drifted between the two pages\nindex.html:\n%s\nledgers.html:\n%s", fleet, ledgers)
	}
	if len(fleet) < 200 {
		t.Errorf("nav block is %d bytes — too small to be the real nav", len(fleet))
	}
	// The nav's own contract, asserted once (it is the same bytes in both):
	// Operations always renders, the ledger groups render only what the
	// index says exists, and a failed index fetch degrades to Operations.
	for _, needle := range []string{"Operations", "Plan", "Ledgers", "roadmap", "milestones", "carbon", "contributors", "prompts", "access"} {
		if !strings.Contains(fleet, needle) {
			t.Errorf("nav block missing %q", needle)
		}
	}
}

// navBlock returns the bytes between the sentinels, failing the test if the
// block is missing or doubled.
func navBlock(t *testing.T, src, name string) string {
	t.Helper()
	if got := strings.Count(src, navSentinelStart); got != 1 {
		t.Fatalf("%s has %d nav-block start sentinels, want 1", name, got)
	}
	if got := strings.Count(src, navSentinelEnd); got != 1 {
		t.Fatalf("%s has %d nav-block end sentinels, want 1", name, got)
	}
	start := strings.Index(src, navSentinelStart)
	nl := strings.Index(src[start:], "\n")
	if nl < 0 {
		t.Fatalf("%s: nav-block start sentinel is not a line", name)
	}
	start += nl + 1
	end := strings.Index(src, navSentinelEnd)
	if end < start {
		t.Fatalf("%s: nav-block end sentinel comes before the start", name)
	}
	return src[start:end]
}

// TestPublishedAssetsMatchEmbeddedBytes is what makes every grep above a real
// contract rather than a test of a file nobody ships: the bytes on disk are
// the bytes //go:embed carries and the publisher writes to the bucket.
func TestPublishedAssetsMatchEmbeddedBytes(t *testing.T) {
	ctx := context.Background()
	s := teststore(t)
	f, err := status.BuildFleet(ctx, s, nil, time.Unix(1000, 0), 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := status.PublishFleet(ctx, s, f); err != nil {
		t.Fatal(err)
	}
	ix, err := status.BuildLedgerIndex(ctx, s, time.Unix(1000, 0), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := status.PublishLedgers(ctx, s, ix); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"index.html", "status.css", "ledgers.html", "ledgers.css"} {
		published, _, err := s.Get(ctx, "status/"+name)
		if err != nil {
			t.Errorf("status/%s not published: %v", name, err)
			continue
		}
		if string(published) != readAsset(t, name) {
			t.Errorf("published status/%s differs from assets/%s", name, name)
		}
	}
}

// within reports whether needle's single occurrence falls inside the function
// that starts at decl — "inside" being everything up to the next declaration
// at the same (two-space) indentation, which is how every function in these
// assets is written.
func within(src, decl, needle string) bool {
	start := strings.Index(src, decl)
	if start < 0 {
		return false
	}
	end := strings.Index(src[start+len(decl):], "\n  function ")
	if end < 0 {
		end = len(src)
	} else {
		end += start + len(decl)
	}
	idx := strings.Index(src, needle)
	return idx >= start && idx < end
}

// withinAt reports whether the byte at idx falls inside the function declared
// at decl — the index form of within, for needles found by regexp.
func withinAt(src, decl string, idx int) bool {
	start := strings.Index(src, decl)
	if start < 0 {
		return false
	}
	end := strings.Index(src[start+len(decl):], "\n  function ")
	if end < 0 {
		end = len(src)
	} else {
		end += start + len(decl)
	}
	return idx >= start && idx < end
}

// assetRegexp lifts a named JavaScript regexp literal out of an asset and
// compiles it with Go's engine, so a pattern the page depends on can be
// tested against real inputs without a JavaScript runtime. Only sound for
// patterns in the common subset — anchors, classes, alternation, bounded
// repeats — which is all these are; a pattern using lookaround or
// backreferences would fail to compile here rather than pass silently.
func assetRegexp(t *testing.T, src, name string) *regexp.Regexp {
	t.Helper()
	decl := "var " + name + " = /"
	start := strings.Index(src, decl)
	if start < 0 {
		t.Fatalf("asset does not declare %s", name)
	}
	rest := src[start+len(decl):]
	end := strings.Index(rest, "/;")
	if end < 0 {
		t.Fatalf("%s is not a regexp literal ending in /;", name)
	}
	pattern := strings.ReplaceAll(rest[:end], "\\/", "/")
	re, err := regexp.Compile(pattern)
	if err != nil {
		t.Fatalf("compiling %s (%s): %v", name, pattern, err)
	}
	return re
}

// funcBody returns the source of the function declared at decl, by the same
// "up to the next two-space-indented function" rule as within.
func funcBody(t *testing.T, src, decl string) string {
	t.Helper()
	start := strings.Index(src, decl)
	if start < 0 {
		t.Fatalf("missing declaration %q", decl)
	}
	rest := src[start:]
	end := strings.Index(rest[len(decl):], "\n  function ")
	if end < 0 {
		return rest
	}
	return rest[:len(decl)+end]
}

// TestLedgerPageBoundsTheWalk: prev_key is tenant content, so a chain can
// point back at an entry the walk has already shown. Nothing in the hash
// chain forbids it (each entry commits to the bytes before it, not to being
// reached once), so the PAGE must: a repeated key stops the walk loudly,
// the same way a key outside the ledger does. Without this, "Load more"
// walks a loop forever, fetching the same entries and growing the page until
// the tab dies.
func TestLedgerPageBoundsTheWalk(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	body := funcBody(t, src, "function walkBatch(")
	for _, needle := range []string{"seen", "stopWalk("} {
		if !strings.Contains(body, needle) {
			t.Errorf("walkBatch must refuse to revisit a key; missing %q", needle)
		}
	}
	if !strings.Contains(src, "chain loops") {
		t.Error("a repeated key must render the loud 'chain loops' error")
	}
}

// TestLedgerPageUnknownValuesAreEmDash: the fleet page's convention, held to
// on a page whose values are tenant JSON. asText renders only strings and
// finite numbers; an empty string, an object, a boolean, a NaN — anything
// that would otherwise print as a blank cell or "[object Object]" — becomes
// the titled em-dash instead.
func TestLedgerPageUnknownValuesAreEmDash(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	body := funcBody(t, src, "function asText(")
	for _, needle := range []string{`typeof value === "number"`, `typeof value === "string"`, "return emDash();"} {
		if !strings.Contains(body, needle) {
			t.Errorf("asText must render only strings and numbers as text; missing %q", needle)
		}
	}
	if !strings.Contains(funcBody(t, src, "function emDash("), `title = "unknown"`) {
		t.Error("the em-dash must carry the fleet page's title so a reader can hover it")
	}
}

// ---- Plan 2 Task 7: the typed renderers ----------------------------------
//
// Same asset-grep discipline as Task 6: these read the shipped bytes and
// assert the properties that keep a typed view from becoming a way around the
// shell's guards. The typed views are the only part of this page that reads
// tenant JSON *as a schema* rather than as opaque text, so what they check
// before they render is the whole contract.

// TestLedgerPageRegistersTypedRenderers: the dispatch table is keyed on the
// LEDGER NAME (plan ruling 12) and holds exactly the two shapes CARLOS
// publishes. The lookup goes through an own-property check, because a ledger
// may legally be named "constructor", "toString" or "valueOf" — all of them
// match ledger.ValidName — and a bare RENDERERS[name] would hand back a
// function off Object.prototype for every one of them.
func TestLedgerPageRegistersTypedRenderers(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	if !strings.Contains(src, "var RENDERERS = {") {
		t.Fatal("ledgers.html must declare the RENDERERS dispatch table")
	}
	for _, needle := range []string{"roadmap: renderRoadmap", "milestones: renderMilestones"} {
		if !strings.Contains(src, needle) {
			t.Errorf("RENDERERS must register %q", needle)
		}
	}
	for _, decl := range []string{
		"function renderRoadmap(", "function renderMilestones(", "function renderGeneric(",
		"function rendererFor(",
	} {
		if !strings.Contains(src, decl) {
			t.Errorf("ledgers.html must define %s", decl)
		}
	}
	lookup := funcBody(t, src, "function rendererFor(")
	if !strings.Contains(lookup, "hasOwnProperty") {
		t.Error("rendererFor must look the name up as an OWN property — a ledger named \"constructor\" is a valid ledger name")
	}
	// And the table is consulted in exactly one place, so a second lookup
	// can't skip the own-property check.
	if got := strings.Count(src, "RENDERERS["); got != 1 {
		t.Errorf("RENDERERS is indexed %d times, want exactly 1 (inside rendererFor)", got)
	}
	if !within(src, "function rendererFor(", "RENDERERS[") {
		t.Error("the RENDERERS lookup must be inside rendererFor")
	}
	// The chain view is what dispatches: a name with no typed renderer keeps
	// the generic browser.
	view := funcBody(t, src, "function renderChainView(")
	for _, needle := range []string{"rendererFor(", "renderGeneric("} {
		if !strings.Contains(view, needle) {
			t.Errorf("renderChainView must dispatch through rendererFor and default to the generic browser; missing %q", needle)
		}
	}
}

// TestTypedRenderersFallBackToGeneric: a consumer app may publish a ledger
// named "roadmap" or "milestones" carrying an entirely different shape (plan
// design decision 5). Both renderers therefore validate the head entry's
// payload BEFORE rendering anything, and hand a mismatch to the generic
// browser — which renders the payload as what it actually is. The shared
// guard also refuses the three chain-integrity failures a typed view must not
// paper over: a head key outside this ledger, an unreadable entry, and an
// entry naming another ledger.
func TestTypedRenderersFallBackToGeneric(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	for _, c := range []struct{ renderer, shape string }{
		{"function renderRoadmap(", "roadmapPayload"},
		{"function renderMilestones(", "milestonePayload"},
		{"function renderCarbon(", "carbonPayload"},
		{"function renderContributors(", "contributorsPayload"},
	} {
		body := funcBody(t, src, c.renderer)
		if !strings.Contains(body, "typedHead(") {
			t.Errorf("%s must validate the head entry through typedHead before rendering", c.renderer)
		}
		if !strings.Contains(body, c.shape) {
			t.Errorf("%s must pass its own shape validator (%s) to the guard", c.renderer, c.shape)
		}
	}
	guard := funcBody(t, src, "function typedHead(")
	for _, needle := range []string{"pathForKey(", "renderGeneric(", "shape(", "ctx.ledger"} {
		if !strings.Contains(guard, needle) {
			t.Errorf("typedHead must pin the head key, check the entry names this ledger, and fall back; missing %q", needle)
		}
	}
	if got := strings.Count(guard, "renderGeneric("); got < 3 {
		t.Errorf("typedHead falls back %d times, want one per refusal (bad key, unreadable entry, wrong shape)", got)
	}

	// Each validator type-checks EVERY field its view renders, and returns
	// null — never a partially-trusted object — on any mismatch.
	roadmap := funcBody(t, src, "function roadmapPayload(")
	for _, needle := range []string{
		`payload.kind !== "roadmap"`, "blob_sha256", "SHA256_RE", "payload.updated",
		"payload.items", "payload.counts", "payload.source", "return null;",
	} {
		if !strings.Contains(roadmap, needle) {
			t.Errorf("roadmapPayload must type-check every rendered field; missing %q", needle)
		}
	}
	milestone := funcBody(t, src, "function milestonePayload(")
	for _, field := range []string{"id", "date", "repo", "title", "ref", "kind"} {
		if !strings.Contains(milestone, "payload."+field) {
			t.Errorf("milestonePayload must type-check payload.%s", field)
		}
	}
	if !strings.Contains(milestone, "return null;") {
		t.Error("milestonePayload must return null on mismatch")
	}
	// Kinds are matched against a LIST, not an object: an object lookup says
	// yes to "constructor" and "toString".
	if !strings.Contains(src, `var MILESTONE_KINDS = ["tag", "pr", "curated"];`) {
		t.Error("the kind allowlist must be an array — an object lookup answers for Object.prototype's keys")
	}
	if !strings.Contains(milestone, "MILESTONE_KINDS.indexOf(") {
		t.Error("milestonePayload must check kind against the allowlist array")
	}
}

// TestRoadmapRendererBuildsBlobKeyLocally is plan ruling 11 in test form: the
// payload carries a HASH and no key, and the renderer addresses the corpus by
// its own <sqid>/<app>/<ledger> plus that hash — so a payload can never steer
// a reader's browser at another object. The fetch still goes through
// pathForKey, so the same pin that guards a walked entry guards the corpus.
func TestRoadmapRendererBuildsBlobKeyLocally(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	if strings.Contains(src, "blob_key") {
		t.Errorf("the roadmap payload carries no key and the page must not look for one: %q must not appear in the asset", "blob_key")
	}
	body := funcBody(t, src, "function roadmapView(")
	for _, needle := range []string{"ctx.sqid", "ctx.app", "ctx.ledger", `"/blobs/"`, "blob_sha256", "pathForKey("} {
		if !strings.Contains(body, needle) {
			t.Errorf("roadmapView must build the corpus key from the page's own route plus the payload's hash; missing %q", needle)
		}
	}
	// The corpus is fetched, like everything else, through the one door.
	if !strings.Contains(body, "fetchJSON(") {
		t.Error("the corpus must be fetched through fetchJSON")
	}
}

// TestRoadmapPageCarriesIntentionsBanner: the standing sentence, verbatim.
// It is the difference between a roadmap page and a promise page, and the
// plan pins the wording, so the test pins the bytes.
func TestRoadmapPageCarriesIntentionsBanner(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	const banner = "Roadmap items are intentions, not commitments — every change to this file is recorded in the chain below."
	if !strings.Contains(src, banner) {
		t.Errorf("ledgers.html must carry the intentions banner verbatim:\n%s", banner)
	}
}

// TestMilestonesRendererGroupsByMonth: the milestones view is a dated feed,
// so it reads as one — newest first, grouped by YYYY-MM, each row carrying a
// kind chip and a title linked through safeHref. The month comes from a date
// this page has already checked the shape of; a payload whose date is
// anything else never reaches the grouping (it fails validation first).
func TestMilestonesRendererGroupsByMonth(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	body := funcBody(t, src, "function emitMilestone(")
	for _, needle := range []string{"slice(0, 7)", "state.month", "monthHeading("} {
		if !strings.Contains(body, needle) {
			t.Errorf("emitMilestone must group rows by YYYY-MM; missing %q", needle)
		}
	}
	row := funcBody(t, src, "function milestoneRow(")
	for _, needle := range []string{"chip-kind", "safeHref(", "m.repo", "m.title", "m.date"} {
		if !strings.Contains(row, needle) {
			t.Errorf("a milestone row is date + kind chip + repo + linked title; missing %q", needle)
		}
	}
	// The date shape the grouping depends on, lifted out and run for real.
	re := assetRegexp(t, src, "MILESTONE_DATE_RE")
	for _, ok := range []string{"2026-08-03", "1999-12-31"} {
		if !re.MatchString(ok) {
			t.Errorf("MILESTONE_DATE_RE rejects a real date: %q", ok)
		}
	}
	for _, bad := range []string{"2026-8-3", "20260803", "2026-08-03T00:00:00Z", "x2026-08-03", "2026-08-033"} {
		if re.MatchString(bad) {
			t.Errorf("MILESTONE_DATE_RE accepts a date it must refuse: %q", bad)
		}
	}
}

// ---- Plan 3 Task 7: the carbon typed renderer ----------------------------
//
// Same asset-grep discipline as Plan 2's Tasks 6-7: these read the shipped
// bytes. Carbon is the first typed view whose page shows DERIVED numbers —
// kilograms, and running totals over them — so what it may derive, and from
// whose numbers, is most of what there is to assert.

// renderersTable lifts the one-line RENDERERS declaration out of the asset as
// a name -> function map, so the dispatch table can be checked as a table
// rather than by substring. Task 8's contributors entry is read by the same
// parser, which is why this is not a list of expected pairs.
func renderersTable(t *testing.T, src string) map[string]string {
	t.Helper()
	const decl = "var RENDERERS = {"
	i := strings.Index(src, decl)
	if i < 0 {
		t.Fatal("ledgers.html must declare the RENDERERS dispatch table")
	}
	rest := src[i+len(decl):]
	j := strings.Index(rest, "}")
	if j < 0 {
		t.Fatal("the RENDERERS declaration is not closed")
	}
	out := map[string]string{}
	for _, pair := range strings.Split(rest[:j], ",") {
		name, fn, ok := strings.Cut(pair, ":")
		if !ok {
			continue
		}
		out[strings.TrimSpace(name)] = strings.TrimSpace(fn)
	}
	return out
}

// TestLedgerPageRegistersCarbonRenderer: carbon joins the dispatch table, and
// joining it changes nothing about how the table is read — one own-property
// lookup, in one place. Every name in the table must also name a function this
// asset actually defines: a key whose renderer is missing would dispatch a
// ledger name at `undefined` and leave the reader on "Loading…" forever.
func TestLedgerPageRegistersCarbonRenderer(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	table := renderersTable(t, src)
	if table["carbon"] != "renderCarbon" {
		t.Errorf("RENDERERS[carbon] = %q, want renderCarbon", table["carbon"])
	}
	for name, fn := range table {
		if !strings.Contains(src, "function "+fn+"(") {
			t.Errorf("RENDERERS registers %q => %s, but ledgers.html defines no such function", name, fn)
		}
	}
	for _, decl := range []string{
		"function renderCarbon(", "function carbonView(", "function carbonPayload(",
		"function emitCarbonRow(", "function carbonRow(",
	} {
		if !strings.Contains(src, decl) {
			t.Errorf("ledgers.html must define %s", decl)
		}
	}
	// Growing the table must not grow the number of lookups into it: a second
	// index would be a second place to forget the own-property check, and
	// "constructor" is a valid ledger name.
	if got := strings.Count(src, "RENDERERS["); got != 1 {
		t.Errorf("RENDERERS is indexed %d times, want exactly 1 (inside rendererFor)", got)
	}
}

// TestCarbonRendererFallsBackToGeneric: a consumer app may publish a ledger
// named "carbon" carrying an entirely different shape, so renderCarbon draws
// NOTHING itself — it hands the head entry to typedHead with its own
// validator and only the callback reaches the view. Falling back before
// anything is drawn is the point: a carbon page half-rendered over a foreign
// shape would be a claim about someone else's kilograms.
func TestCarbonRendererFallsBackToGeneric(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	body := funcBody(t, src, "function renderCarbon(")
	for _, needle := range []string{"typedHead(", "carbonPayload", "carbonView("} {
		if !strings.Contains(body, needle) {
			t.Errorf("renderCarbon must validate the head entry through typedHead before rendering; missing %q", needle)
		}
	}
	if strings.Contains(body, "root()") {
		t.Error("renderCarbon must not touch the page itself — typedHead decides whether the typed view runs at all")
	}
	// Its declaration plus exactly one call site, inside that callback. A
	// second call site would be a way onto the page around the guard.
	if got := strings.Count(src, "carbonView("); got != 2 {
		t.Errorf("carbonView appears %d times, want its declaration plus exactly one call from renderCarbon", got)
	}
}

// TestCarbonPayloadValidatorChecksEveryRenderedField: the wire carries int64
// and float64 out of Go, but arbitrary JSON into a browser. Every field this
// view renders is checked for the type it is rendered AS — and the figures are
// checked as finite numbers, because a token count that arrived as a string
// would concatenate into the running totals rather than adding to them.
func TestCarbonPayloadValidatorChecksEveryRenderedField(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	body := funcBody(t, src, "function carbonPayload(")
	for _, field := range []string{
		"period_start", "period_end", "source", "basis", "note", "not_counted",
		"sessions", "output_tokens", "fresh_input_tokens", "cache_read_tokens",
		"kg_low", "kg_central", "kg_high", "factors_mg_co2e_per_output_token",
	} {
		if !strings.Contains(body, "payload."+field) {
			t.Errorf("carbonPayload must type-check payload.%s", field)
		}
	}
	for _, needle := range []string{"isRecord(", "isNumber(", "return null;"} {
		if !strings.Contains(body, needle) {
			t.Errorf("carbonPayload must refuse a non-object and return null on mismatch; missing %q", needle)
		}
	}
	// The factors block is a RECORD of finite numbers. An array of three
	// numbers would index and render just fine, and would not be the shape
	// carbon publishes.
	factors := funcBody(t, src, "function carbonFactors(")
	for _, needle := range []string{"isRecord(", "isNumber(", "Object.keys("} {
		if !strings.Contains(factors, needle) {
			t.Errorf("carbonFactors must check a record of finite numbers; missing %q", needle)
		}
	}
	if !strings.Contains(funcBody(t, src, "function isNumber("), "Number.isFinite") {
		t.Error(`isNumber must use Number.isFinite — the global isFinite coerces, and isFinite("") is true`)
	}
	// The period shape the row renders as a date range, lifted out and run
	// against real inputs the way the milestone date is.
	re := assetRegexp(t, src, "CARBON_DAY_RE")
	for _, ok := range []string{"2026-08-01", "1999-12-31"} {
		if !re.MatchString(ok) {
			t.Errorf("CARBON_DAY_RE rejects a real UTC day: %q", ok)
		}
	}
	for _, bad := range []string{"2026-8-1", "20260801", "2026-08-01T00:00:00Z", "x2026-08-01", "2026-08-011"} {
		if re.MatchString(bad) {
			t.Errorf("CARBON_DAY_RE accepts a day it must refuse: %q", bad)
		}
	}
}

// TestCarbonTotalsLabelStatesItsCoverage is plan ruling 20 in test form. The
// page never walks an unbounded chain to produce a headline, so the totals are
// running totals — and the label says exactly what they cover, in two
// different wordings depending on whether the walk has reached genesis.
func TestCarbonTotalsLabelStatesItsCoverage(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	for _, wording := range []string{"loaded so far", "totals over the whole chain"} {
		if !strings.Contains(src, wording) {
			t.Errorf("the totals strip must state its coverage; missing the %q wording", wording)
		}
	}
	label := funcBody(t, src, "function carbonTotalsLabel(")
	if !strings.Contains(label, "head.count") {
		t.Error("the partial label must say how many entries the chain claims, from HEAD's own count")
	}
	// The totals accumulate on the WALK's own state, so "Load more" adds to
	// them instead of restarting them and no extra fetch is spent on a
	// headline number.
	emit := funcBody(t, src, "function emitCarbonRow(")
	for _, needle := range []string{"state.totals", "prev_key", "renderCarbonTotals("} {
		if !strings.Contains(emit, needle) {
			t.Errorf("emitCarbonRow must accumulate on state and re-label as the walk moves; missing %q", needle)
		}
	}
	add := funcBody(t, src, "function addCarbonTotals(")
	for _, field := range []string{
		"sessions", "output_tokens", "fresh_input_tokens", "cache_read_tokens",
		"kg_low", "kg_central", "kg_high",
	} {
		if !strings.Contains(add, field) {
			t.Errorf("the running totals must sum %s", field)
		}
	}
	if !strings.Contains(funcBody(t, src, "function addNumber("), "isNumber(") {
		t.Error("a running sum must stop being a number the moment it stops being finite — Infinity is not a total")
	}
	// An entry that fails validation is REPORTED where its row would be, never
	// skipped: the reader can see how many entries the chain claims, so a
	// silent skip would make the totals a lie about a length they can count.
	if !strings.Contains(emit, "problem(") {
		t.Error("an entry that is not a carbon row must render a problem() where its row would be")
	}
}

// TestCarbonPageShowsFactorsFromThePayload: kg_* are derived numbers, and the
// numbers they were derived from travel in every entry (plan ruling 6). The
// page renders THOSE, and carries no factor of its own — a constant here could
// contradict the chain it is drawn beside, and would go stale the day the
// factors are revised.
func TestCarbonPageShowsFactorsFromThePayload(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	body := funcBody(t, src, "function carbonFactorNodes(")
	for _, needle := range []string{
		"factors_mg_co2e_per_output_token", "carbonFactors(", "Object.keys(",
		"mg CO₂e per output token",
	} {
		if !strings.Contains(body, needle) {
			t.Errorf("the factors line must come from the head entry's own payload; missing %q", needle)
		}
	}
	for _, constant := range []string{"0.55", "3.0", "0.1", "FactorCentral", "FactorLow", "FactorHigh"} {
		if strings.Contains(src, constant) {
			t.Errorf("ledgers.html must carry no carbon factor of its own; found %q", constant)
		}
	}
	// And the page never re-derives kilograms either: it shows the ones the
	// entry published, which is exactly what a reader can check against the
	// entry bytes the row links to.
	row := funcBody(t, src, "function carbonRow(")
	for _, needle := range []string{"p.kg_central", "p.kg_low", "p.kg_high"} {
		if !strings.Contains(row, needle) {
			t.Errorf("a row must show the kilograms the entry itself published; missing %q", needle)
		}
	}
	// The row shape the plan names, end to end.
	for _, needle := range []string{
		"p.period_start", "p.period_end", "p.source", "p.basis", "p.sessions",
		"p.output_tokens", "p.fresh_input_tokens", "p.cache_read_tokens", "p.note",
		`safeHref(path, "entry")`,
	} {
		if !strings.Contains(row, needle) {
			t.Errorf("carbonRow must render %q", needle)
		}
	}
}

// TestCarbonPageShowsNotCounted: the honesty statement is PUBLISHED DATA
// (plan ruling 6), so it is rendered from the entry's own payload as a text
// node. The wording itself is not in this asset — internal/ledger/carbon
// holds it and its own contract test pins it — because a second copy here
// would be an unpinned version that could drift from the numbers it qualifies.
func TestCarbonPageShowsNotCounted(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	body := funcBody(t, src, "function carbonView(")
	if !strings.Contains(body, "asText(payload.not_counted)") {
		t.Error("carbonView must render the entry's own not_counted string as a text node")
	}
	if strings.Contains(src, "Not counted:") {
		t.Error("the not_counted wording lives in the chain, not in this asset")
	}
}

// TestCarbonBasisMatchedAgainstArray: basis reaches a CSS class name, so it is
// allowlisted rather than merely typed — and the allowlist is an ARRAY. An
// object lookup answers yes for "constructor", "toString" and "valueOf", every
// one of which is a string a payload may carry.
func TestCarbonBasisMatchedAgainstArray(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	if !strings.Contains(src, `var CARBON_BASES = ["measured", "extrapolated"];`) {
		t.Error("the basis allowlist must be an array — an object lookup answers for Object.prototype's keys")
	}
	if !strings.Contains(funcBody(t, src, "function carbonPayload("), "CARBON_BASES.indexOf(") {
		t.Error("carbonPayload must check basis against the allowlist array")
	}
	if !strings.Contains(funcBody(t, src, "function carbonRow("), "chip-basis-") {
		t.Error("the basis chip's class is built from the allowlisted value, which is why it is allowlisted")
	}
}

// TestCarbonWholeChainLabelNamesTheHeadClaim: "totals over the whole chain" is
// a coverage CLAIM, and the only evidence behind it is prev_key == "" on the
// last entry walked — which is tenant content. A damaged or truncated chain can
// therefore present five periods as a lifetime figure. When the walk reaches a
// genesis it passed fewer entries than HEAD counts, the label says so, so the
// strongest wording on the page can never be made by dropping entries. The
// normal path — a walk that covered everything HEAD claims — keeps its wording
// byte-identical.
func TestCarbonWholeChainLabelNamesTheHeadClaim(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	label := funcBody(t, src, "function carbonTotalsLabel(")
	if !strings.Contains(label, `"totals over the whole chain (" + t.periods + periodsWord(t.periods) + ")"`) {
		t.Error("the whole-chain wording must stay byte-identical on the normal path")
	}
	if !strings.Contains(label, "HEAD claims ") {
		t.Error(`a genesis reached after fewer entries than HEAD counts must admit it: the label must carry the "HEAD claims" wording`)
	}
	for _, needle := range []string{"t.covered", "head.count", "isNumber("} {
		if !strings.Contains(label, needle) {
			t.Errorf("the short-walk admission must compare what the walk covered against HEAD's own count; missing %q", needle)
		}
	}
	// covered is recorded where genesis is detected, and counts THIS entry:
	// walkBatch increments state.shown only after emit returns, so a raw
	// state.shown read at that moment is one short and would fire the
	// admission on every complete walk.
	emit := funcBody(t, src, "function emitCarbonRow(")
	if !strings.Contains(emit, "state.shown + 1") {
		t.Error("emitCarbonRow must record coverage as state.shown + 1 — walkBatch has not counted this entry yet")
	}
	if !strings.Contains(emit, "covered") {
		t.Error("emitCarbonRow must record how far the walk got when it reaches genesis")
	}
}

// ---- Plan 3 Task 8: the contributors typed renderer ----------------------
//
// Same asset-grep discipline as every typed view before it. Contributors is
// the first page whose subject is PEOPLE, and the first whose payload carries
// a third-party image URL — so most of what there is to assert is about what
// this page refuses to do with either.

// TestLedgerPageRegistersContributorsRenderer: contributors joins the dispatch
// table, and joining it changes nothing about how the table is read. The view
// itself walks the chain through the same scaffold every other view uses — the
// head entry is the current list, and the chain below it is the record of how
// that list changed.
func TestLedgerPageRegistersContributorsRenderer(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	table := renderersTable(t, src)
	if table["contributors"] != "renderContributors" {
		t.Errorf("RENDERERS[contributors] = %q, want renderContributors", table["contributors"])
	}
	for name, fn := range table {
		if !strings.Contains(src, "function "+fn+"(") {
			t.Errorf("RENDERERS registers %q => %s, but ledgers.html defines no such function", name, fn)
		}
	}
	for _, decl := range []string{
		"function renderContributors(", "function contributorsView(",
		"function contributorsPayload(", "function contributorRow(",
		"function contributorCard(", "function emitContributorsRow(",
		"function initials(",
	} {
		if !strings.Contains(src, decl) {
			t.Errorf("ledgers.html must define %s", decl)
		}
	}
	if got := strings.Count(src, "RENDERERS["); got != 1 {
		t.Errorf("RENDERERS is indexed %d times, want exactly 1 (inside rendererFor)", got)
	}
	// The head entry IS the current list, so the page's main content costs one
	// fetch and no walk. The change history below is the same machinery every
	// other view walks with — same pin, same page size, same cycle bound.
	view := funcBody(t, src, "function contributorsView(")
	for _, needle := range []string{"chainScaffold(", "chainState(", "walkBatch(", "PAGE_SIZE", "emitContributorsRow"} {
		if !strings.Contains(view, needle) {
			t.Errorf("contributorsView must page its change history through the shared walk; missing %q", needle)
		}
	}
	for _, needle := range []string{"payload.updated_at", "payload.metric", "payload.repo", "payload.contributors"} {
		if !strings.Contains(view, needle) {
			t.Errorf("the header line must name what the snapshot covers; missing %q", needle)
		}
	}
	// One history row per chain entry: when it was written, which entry it is,
	// how many people it listed, and what it claimed as its own update time. A
	// row whose payload doesn't validate keeps em-dashes rather than vanishing.
	row := funcBody(t, src, "function emitContributorsRow(")
	for _, needle := range []string{"entry.ts", "sha12(", "safeHref(path", "contributors.length", "updated_at", "emDash()"} {
		if !strings.Contains(row, needle) {
			t.Errorf("a change-history row is ts + entry + contributor count + updated_at; missing %q", needle)
		}
	}
}

// TestContributorsRendererFallsBackToGeneric: a consumer app may publish a
// ledger named "contributors" carrying an entirely different shape, so
// renderContributors draws NOTHING itself — it hands the head entry to
// typedHead with its own validator, and only the callback reaches the view.
func TestContributorsRendererFallsBackToGeneric(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	body := funcBody(t, src, "function renderContributors(")
	for _, needle := range []string{"typedHead(", "contributorsPayload", "contributorsView("} {
		if !strings.Contains(body, needle) {
			t.Errorf("renderContributors must validate the head entry through typedHead before rendering; missing %q", needle)
		}
	}
	if strings.Contains(body, "root()") {
		t.Error("renderContributors must not touch the page itself — typedHead decides whether the typed view runs at all")
	}
	if got := strings.Count(src, "contributorsView("); got != 2 {
		t.Errorf("contributorsView appears %d times, want its declaration plus exactly one call from renderContributors", got)
	}
}

// TestContributorsPayloadValidatorChecksEveryRenderedField: the head entry's
// payload is not a summary of this page's content — it IS the content, drawn as
// one card per row. Every field a card renders is checked for the type it is
// rendered as, on every row, before a single card exists: a page that drew 199
// people and an "[object Object]" would be publishing a claim about someone.
func TestContributorsPayloadValidatorChecksEveryRenderedField(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	body := funcBody(t, src, "function contributorsPayload(")
	for _, field := range []string{"updated_at", "repo", "metric", "contributors"} {
		if !strings.Contains(body, "payload."+field) {
			t.Errorf("contributorsPayload must type-check payload.%s", field)
		}
	}
	for _, needle := range []string{"isRecord(", "Array.isArray(", "contributorRow(", "MAX_CONTRIBUTOR_ROWS", "return null;"} {
		if !strings.Contains(body, needle) {
			t.Errorf("contributorsPayload must refuse a non-object, a non-array list, an oversize list and any bad row; missing %q", needle)
		}
	}
	// Every field of a row, checked for what the card does with it. commits is
	// a FINITE NUMBER specifically: it is printed as a count, and a string
	// would print whatever the payload wrote in place of one.
	row := funcBody(t, src, "function contributorRow(")
	for _, field := range []string{"id", "kind", "name", "bio", "commits", "url"} {
		if !strings.Contains(row, "row."+field) {
			t.Errorf("contributorRow must type-check row.%s", field)
		}
	}
	for _, needle := range []string{"isRecord(", "isNumber(", "CONTRIBUTOR_KINDS.indexOf(", "return null;"} {
		if !strings.Contains(row, needle) {
			t.Errorf("contributorRow must check every rendered field and return null on mismatch; missing %q", needle)
		}
	}
}

// TestContributorsMaxRowsMatchesPackageCap (Task 8 review pin): the asset's
// MAX_CONTRIBUTOR_ROWS is a hand-copied literal, not a generated one — its
// own comment says it "mirrors contributors.MaxContributors". A page that
// silently drifted from the package's cap would either refuse a payload the
// generator considers valid, or (the more dangerous direction) accept more
// rows than the generator's own worst-case-size contract test proves fit in
// the payload cap. This test fails the moment the two numbers disagree,
// which is the only thing standing between a package-side cap change and a
// page that quietly stops matching it.
func TestContributorsMaxRowsMatchesPackageCap(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	m := regexp.MustCompile(`var MAX_CONTRIBUTOR_ROWS = (\d+);`).FindStringSubmatch(src)
	if m == nil {
		t.Fatal("ledgers.html: no `var MAX_CONTRIBUTOR_ROWS = <n>;` literal found")
	}
	got, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatalf("MAX_CONTRIBUTOR_ROWS literal %q: %v", m[1], err)
	}
	if got != contributors.MaxContributors {
		t.Errorf("MAX_CONTRIBUTOR_ROWS = %d, want contributors.MaxContributors = %d", got, contributors.MaxContributors)
	}
}

// TestContributorsPageNeverLoadsARemoteImage is plan ruling 19 in test form,
// and it is the whole reason this page exists in the shape it does. A privacy
// ledger that loaded a third-party portrait would hand every reader's IP
// address and user agent to another host to draw a face. The published field
// carrying that URL is not read by this asset AT ALL — not into a variable, not
// into a comment — because a field that is never named can never be rendered,
// and that is a property a grep can hold forever.
func TestContributorsPageNeverLoadsARemoteImage(t *testing.T) {
	for _, name := range []string{"ledgers.html", "ledgers.css"} {
		src := readAsset(t, name)
		for _, banned := range []string{
			"<img", "createElement(\"img\")", "createElement('img')", "new Image",
			"background-image", "list-style-image", "<picture", "srcset",
		} {
			if strings.Contains(src, banned) {
				t.Errorf("%s must never load or draw an image; found %q", name, banned)
			}
		}
		// <svg is banned separately, and for a different reason than the
		// image checks above: inline SVG makes no network request of its
		// own, so it is not a fetch risk. It is banned because this page's
		// nav block must stay byte-identical with index.html's
		// (TestNavBlockIdenticalInBothPages) — any hand-rolled SVG here, in
		// the nav or anywhere else, would be a second copy of markup with no
		// test holding it in sync, exactly the drift the sentinel-delimited
		// block exists to catch. Icons live in internal/console/icons.go as
		// vendored Lucide chrome; this status page carries none.
		if strings.Contains(src, "<svg") {
			t.Errorf("%s must never draw inline SVG — not a fetch risk, but untracked markup the nav byte-identity tripwire can't hold in sync", name)
		}
		// The field name itself, case-insensitively, anywhere in the file.
		if strings.Contains(strings.ToLower(src), "avatar") {
			t.Errorf("%s must not name the portrait field at all — the surest way never to render it", name)
		}
		// Any .src assignment, spaced or not. The trailing [^=] keeps a
		// comparison from reading as an assignment, the same way the href
		// guard is written.
		srcAssign := regexp.MustCompile(`\.src\s*=[^=]`)
		if found := srcAssign.FindAllStringIndex(src, -1); len(found) != 0 {
			t.Errorf("%s assigns .src %d times, want 0 — nothing on this page loads a resource by URL", name, len(found))
		}
	}
}

// TestContributorsPageLinksThroughSafeHref: a contributor's url is public
// GitHub identity out of a tenant payload, so it becomes clickable in exactly
// one way — safeHref, with the name as the label. A row with no url renders its
// name as inert text rather than as a dead link, which is safeHref's own
// behaviour and is asserted where that behaviour lives.
func TestContributorsPageLinksThroughSafeHref(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	card := funcBody(t, src, "function contributorCard(")
	if !strings.Contains(card, "safeHref(c.url, c.name)") {
		t.Error("a contributor's name must be linked through safeHref(c.url, c.name)")
	}
	for _, needle := range []string{"initials(", "c.kind", "c.commits", "c.bio"} {
		if !strings.Contains(card, needle) {
			t.Errorf("a card is an initials disc, a linked name, a kind chip, a commit count and a bio; missing %q", needle)
		}
	}
	// The disc is DRAWN from the name's own letters. Nothing is fetched to
	// make it, which is why the card can carry a face-shaped thing at all.
	marks := funcBody(t, src, "function initials(")
	for _, needle := range []string{"codePointAt(", "toUpperCase()"} {
		if !strings.Contains(marks, needle) {
			t.Errorf("initials must take the name's own first letters; missing %q", needle)
		}
	}
	// The bio is a tenant's sentence about a person: a text node, like every
	// other value on these pages.
	if !strings.Contains(card, `element("p", "person-bio", c.bio)`) {
		t.Error("the bio must reach the page as a text node through element()")
	}
}

// TestContributorsPageShowsKindChips: which contributions were made by a person
// and which by a model is the fact this ledger exists to publish (plan ruling
// 15), so it is a chip on every card and not a footnote. kind reaches a CSS
// class name, so it is allowlisted against an ARRAY — an object lookup answers
// yes for "constructor", "toString" and "valueOf", every one of which is a
// string a payload may carry.
func TestContributorsPageShowsKindChips(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	if !strings.Contains(src, `var CONTRIBUTOR_KINDS = ["human", "ai"];`) {
		t.Error("the kind allowlist must be an array — an object lookup answers for Object.prototype's keys")
	}
	if !strings.Contains(funcBody(t, src, "function contributorRow("), "CONTRIBUTOR_KINDS.indexOf(") {
		t.Error("contributorRow must check kind against the allowlist array")
	}
	card := funcBody(t, src, "function contributorCard(")
	if !strings.Contains(card, "chip-who-") {
		t.Error("the kind chip's class is built from the allowlisted value, which is why it is allowlisted")
	}
	css := readAsset(t, "ledgers.css")
	for _, class := range []string{".chip-who", ".person-initials"} {
		if !strings.Contains(css, class) {
			t.Errorf("ledgers.css must style %s", class)
		}
	}
}

// TestContributorsPageCarriesSelfHideSentence: the standing line, verbatim. It
// is the page's answer to the only question a directory of named people owes an
// answer to, and the plan pins the wording, so the test pins the bytes.
func TestContributorsPageCarriesSelfHideSentence(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	const line = "Names, links and biographies are public GitHub identity, published by the person they describe. Anyone listed can remove themselves; a hidden contributor appears nowhere in this feed."
	if !strings.Contains(src, line) {
		t.Errorf("ledgers.html must carry the self-hide sentence verbatim:\n%s", line)
	}
}

// ---- Plan 4 Task 11: the prompts typed renderer --------------------------
//
// Same asset-grep discipline as every typed view before it. Prompts is the
// first view whose page content is a CORPUS OF BLOBS rather than a payload —
// three fetches deep, every one of them addressed by a sha out of a document
// the tenant wrote — and the first whose rendered text is a human's own
// prose. So most of what there is to assert is about where a key may come
// from, and about what the page is allowed to say about material it does not
// show.

// promptsAssetStrings lifts a named JavaScript array-of-strings literal out of
// an asset, so a vocabulary the page hard-codes can be compared against the
// Go package that defines it. Same idea as assetRegexp: the asset is the
// shipped artefact, so the test reads its bytes rather than a copy.
func promptsAssetStrings(t *testing.T, src, name string) []string {
	t.Helper()
	decl := "var " + name + " = ["
	start := strings.Index(src, decl)
	if start < 0 {
		t.Fatalf("asset does not declare %s", name)
	}
	rest := src[start+len(decl):]
	end := strings.Index(rest, "];")
	if end < 0 {
		t.Fatalf("%s is not an array literal ending in ];", name)
	}
	var out []string
	for _, m := range regexp.MustCompile(`"([^"]*)"`).FindAllStringSubmatch(rest[:end], -1) {
		out = append(out, m[1])
	}
	return out
}

// TestLedgerPageRegistersPromptsRenderer: prompts joins the dispatch table,
// and joining it changes nothing about how the table is read — one
// own-property lookup, in one place. The view itself walks its change history
// through the same scaffold every other view uses, and labels that walk's
// coverage with Plan 3's hardening: "the whole chain" rests on one
// tenant-written empty prev_key, so a walk that reached genesis having passed
// fewer entries than HEAD counts has to say so.
func TestLedgerPageRegistersPromptsRenderer(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	table := renderersTable(t, src)
	if table["prompts"] != "renderPrompts" {
		t.Errorf("RENDERERS[prompts] = %q, want renderPrompts", table["prompts"])
	}
	for name, fn := range table {
		if !strings.Contains(src, "function "+fn+"(") {
			t.Errorf("RENDERERS registers %q => %s, but ledgers.html defines no such function", name, fn)
		}
	}
	for _, decl := range []string{
		"function renderPrompts(", "function promptsView(", "function promptsPayload(",
		"function corpusManifest(", "function promptsIndex(", "function emitSessionRow(",
		"function sessionView(", "function emitPromptsRow(", "function markerNodes(",
		"function promptsBlobPath(",
	} {
		if !strings.Contains(src, decl) {
			t.Errorf("ledgers.html must define %s", decl)
		}
	}
	if got := strings.Count(src, "RENDERERS["); got != 1 {
		t.Errorf("RENDERERS is indexed %d times, want exactly 1 (inside rendererFor)", got)
	}

	// The header commits to what the CHAIN ENTRY claims — the corpus below it
	// is fetched, and a header drawn from the fetched corpus would be the
	// corpus vouching for itself.
	view := funcBody(t, src, "function promptsMetaNodes(")
	for _, needle := range []string{
		"payload.contributor", "payload.source", "payload.sessions", "payload.prompts",
		"payload.summarised", "payload.redactions", "payload.manifest_sha256", "HEAD.json",
	} {
		if !strings.Contains(view, needle) {
			t.Errorf("the header must name the contributor, the source, the four counts, the manifest sha and the HEAD object; missing %q", needle)
		}
	}
	body := funcBody(t, src, "function promptsView(")
	for _, needle := range []string{"chainScaffold(", "chainState(", "walkBatch(", "PAGE_SIZE", "emitPromptsRow"} {
		if !strings.Contains(body, needle) {
			t.Errorf("promptsView must page its change history through the shared walk; missing %q", needle)
		}
	}

	// One history row per chain entry. A row whose payload doesn't validate
	// keeps em-dashes rather than vanishing: the entry is in the chain either
	// way, and the chain is the record.
	row := funcBody(t, src, "function emitPromptsRow(")
	for _, needle := range []string{"entry.ts", "sha12(", "safeHref(path", "p.sessions", "p.prompts", "p.redactions", "emDash()"} {
		if !strings.Contains(row, needle) {
			t.Errorf("a change-history row is ts + entry + sessions + prompts + redactions; missing %q", needle)
		}
	}

	// Plan 3's whole-chain-coverage hardening, carried: the strongest label on
	// the page is checked against HEAD's own count before it is made, and
	// coverage counts THIS entry because walkBatch has not counted it yet.
	label := funcBody(t, src, "function promptsCoverageNodes(")
	for _, needle := range []string{"HEAD claims ", "t.covered", "head.count", "isNumber(", "loaded so far"} {
		if !strings.Contains(label, needle) {
			t.Errorf("the coverage label must compare what the walk covered against HEAD's own count; missing %q", needle)
		}
	}
	if !strings.Contains(row, "state.shown + 1") {
		t.Error("emitPromptsRow must record coverage as state.shown + 1 — walkBatch has not counted this entry yet")
	}
	if !strings.Contains(row, "prev_key") {
		t.Error("emitPromptsRow must read genesis off prev_key, before the shape check")
	}
}

// TestPromptsRendererFallsBackToGeneric: a consumer app may publish a ledger
// named "prompts" carrying an entirely different shape, so renderPrompts draws
// NOTHING itself — it hands the head entry to typedHead with its own
// validator, and only the callback reaches the view.
func TestPromptsRendererFallsBackToGeneric(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	body := funcBody(t, src, "function renderPrompts(")
	for _, needle := range []string{"typedHead(", "promptsPayload", "promptsView("} {
		if !strings.Contains(body, needle) {
			t.Errorf("renderPrompts must validate the head entry through typedHead before rendering; missing %q", needle)
		}
	}
	if strings.Contains(body, "root()") {
		t.Error("renderPrompts must not touch the page itself — typedHead decides whether the typed view runs at all")
	}
	if got := strings.Count(src, "promptsView("); got != 2 {
		t.Errorf("promptsView appears %d times, want its declaration plus exactly one call from renderPrompts", got)
	}
}

// TestPromptsPayloadValidatorChecksEveryRenderedField: the chain entry is the
// only thing this view renders before it fetches anything, so every field of
// it that reaches the page is checked for the type it is rendered as — and
// manifest_sha256 is checked against SHA256_RE specifically, because it is the
// one field that becomes part of a URL.
func TestPromptsPayloadValidatorChecksEveryRenderedField(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	body := funcBody(t, src, "function promptsPayload(")
	for _, field := range []string{
		"kind", "manifest_sha256", "contributor", "source",
		"sessions", "prompts", "summarised", "redactions", "redacted",
	} {
		if !strings.Contains(body, "payload."+field) {
			t.Errorf("promptsPayload must type-check payload.%s", field)
		}
	}
	for _, needle := range []string{"isRecord(", "isNumber(", "SHA256_RE", "return null;"} {
		if !strings.Contains(body, needle) {
			t.Errorf("promptsPayload must refuse a non-object, a non-sha manifest hash and a non-number count; missing %q", needle)
		}
	}
	// redacted is a RECORD of finite numbers, the same shape check carbon's
	// factors block gets: an array of fourteen numbers would index and render
	// just fine while not being the shape the registry publishes.
	red := funcBody(t, src, "function promptsRedacted(")
	for _, needle := range []string{"isRecord(", "isNumber(", "Object.keys("} {
		if !strings.Contains(red, needle) {
			t.Errorf("promptsRedacted must check a record of finite numbers; missing %q", needle)
		}
	}
	// The two fetched documents are validated too, before a single row exists.
	man := funcBody(t, src, "function corpusManifest(")
	for _, needle := range []string{"isRecord(", "files", "return null;"} {
		if !strings.Contains(man, needle) {
			t.Errorf("corpusManifest must check the manifest is an object naming a files map; missing %q", needle)
		}
	}
	ix := funcBody(t, src, "function promptsIndex(")
	for _, field := range []string{"note", "why", "totals", "sessions"} {
		if !strings.Contains(ix, "raw."+field) {
			t.Errorf("promptsIndex must type-check raw.%s", field)
		}
	}
	for _, needle := range []string{"isRecord(", "Array.isArray(", "MAX_SESSION_ROWS", "return null;"} {
		if !strings.Contains(ix, needle) {
			t.Errorf("promptsIndex must refuse a non-object, a non-array session list and an oversize one; missing %q", needle)
		}
	}
	row := funcBody(t, src, "function promptsSessionRow(")
	for _, field := range []string{"id", "started_at", "prompts"} {
		if !strings.Contains(row, "row."+field) {
			t.Errorf("promptsSessionRow must type-check row.%s", field)
		}
	}
	turn := funcBody(t, src, "function promptsTurn(")
	for _, field := range []string{"n", "role", "ts"} {
		if !strings.Contains(turn, "turn."+field) {
			t.Errorf("promptsTurn must type-check turn.%s", field)
		}
	}
	if !strings.Contains(turn, "PROMPT_ROLES.indexOf(") {
		t.Error("a turn's role reaches a CSS class name, so it must be allowlisted against the array")
	}
	if !strings.Contains(src, `var PROMPT_ROLES = ["user", "assistant"];`) {
		t.Error("the role allowlist must be an array — an object lookup answers for Object.prototype's keys")
	}
}

// TestPromptsMaxSessionRowsMatchesPackageCap: MAX_SESSION_ROWS is a
// hand-copied literal mirroring prompts.MaxSessions, the number index.json
// refuses past rather than truncating. A page that accepted more rows than the
// generator will ever write would be drawing an unbounded tenant list.
func TestPromptsMaxSessionRowsMatchesPackageCap(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	m := regexp.MustCompile(`var MAX_SESSION_ROWS = (\d+);`).FindStringSubmatch(src)
	if m == nil {
		t.Fatal("ledgers.html: no `var MAX_SESSION_ROWS = <n>;` literal found")
	}
	got, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatalf("MAX_SESSION_ROWS literal %q: %v", m[1], err)
	}
	if got != prompts.MaxSessions {
		t.Errorf("MAX_SESSION_ROWS = %d, want prompts.MaxSessions = %d", got, prompts.MaxSessions)
	}
}

// TestPromptsPageBuildsBlobKeysFromItsOwnContext is plan ruling 6 in test form,
// one level deeper than the roadmap's: the corpus is a MAP of shas written by
// a tenant, and every one of them is addressed by this page's own
// <sqid>/<app>/<ledger> plus that sha, through the same pathForKey pin. A
// manifest carrying an absolute path, a foreign key, or anything else that is
// not a bare sha256 therefore produces no fetch at all.
func TestPromptsPageBuildsBlobKeysFromItsOwnContext(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	body := funcBody(t, src, "function promptsBlobPath(")
	for _, needle := range []string{"ctx.sqid", "ctx.app", "ctx.ledger", `"/blobs/"`, "SHA256_RE", "pathForKey("} {
		if !strings.Contains(body, needle) {
			t.Errorf("promptsBlobPath must build the key from the page's own route plus a checked sha; missing %q", needle)
		}
	}
	// Every prompts-side fetch goes through it, and nothing in the prompts view
	// reaches pathForKey with a tenant value of its own.
	for _, fn := range []string{"function promptsCorpus(", "function emitSessionRow(", "function sessionView("} {
		part := funcBody(t, src, fn)
		if !strings.Contains(part, "promptsBlobPath(") {
			t.Errorf("%s must address a blob through promptsBlobPath", fn)
		}
		if strings.Contains(part, "pathForKey(") {
			t.Errorf("%s must not call pathForKey directly — promptsBlobPath is where a sha is checked", fn)
		}
	}
	// A logical file NAME out of the manifest is a text node and never a path
	// segment: the only thing the page takes out of that map is the sha it
	// maps to, read as an own property.
	lookup := funcBody(t, src, "function corpusFileSHA(")
	if !strings.Contains(lookup, "hasOwnProperty") {
		t.Error("the manifest's files map is tenant JSON — a name must be read as an OWN property")
	}
	if got := strings.Count(src, `"/blobs/"`); got != 2 {
		t.Errorf(`ledgers.html builds a blobs/ key in %d places, want exactly 2 (roadmapView and promptsBlobPath)`, got)
	}
}

// TestPromptsPageRefusesANonSHAManifestEntry: a sha that fails SHA256_RE
// renders a problem() where its row would be, never a skip. The manifest is a
// map a tenant wrote, and a silently-dropped entry on a page that also prints
// how many files the corpus holds would read as "that session has no content".
func TestPromptsPageRefusesANonSHAManifestEntry(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	body := funcBody(t, src, "function promptsBlobPath(")
	if !strings.Contains(body, `return "";`) {
		t.Error("promptsBlobPath must return the empty string — the page's word for refused — rather than a guessed path")
	}
	for _, fn := range []string{"function promptsCorpus(", "function emitSessionRow(", "function sessionView("} {
		part := funcBody(t, src, fn)
		if !strings.Contains(part, `=== ""`) {
			t.Errorf("%s must test promptsBlobPath's refusal", fn)
		}
		if !strings.Contains(part, "problem(") {
			t.Errorf("%s must render a problem() where the refused object's content would be", fn)
		}
	}
	// And the refusal names the file it refused — as TEXT, which is the only
	// thing a manifest name is ever allowed to become.
	if !strings.Contains(funcBody(t, src, "function emitSessionRow("), "name") {
		t.Error("the refusal must name the corpus file it would not fetch")
	}
}

// TestPromptsPageRendersTombstonesDistinctly is ruling 14 in test form: a
// withheld session is a DECLARED absence and must not look like silence. Its
// row carries the date, the prompt count, a withheld chip and the reason word
// — and no link, no snippet and no summary, because there is nothing published
// to link to and a tombstone that offered a preview would be publishing the
// thing it says it withheld.
func TestPromptsPageRendersTombstonesDistinctly(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	// A withheld row takes its own branch before anything a published session
	// gets is built — the fields differ, not just the styling.
	row := funcBody(t, src, "function emitSessionRow(")
	for _, needle := range []string{"withheldReasonOf(", "tombstoneRow(", "problem("} {
		if !strings.Contains(row, needle) {
			t.Errorf("emitSessionRow must send a withheld row down its own branch; missing %q", needle)
		}
	}
	// A `withheld` that is present but is not a reason word — true, 0, an
	// object, "" — must NOT take the ordinary-session branch. That direction
	// loses the chip, the reason and the standing line, which is a withheld
	// session rendering as a published one: the exact failure ruling 14 exists
	// to prevent. It fails loudly the other way instead.
	kind := funcBody(t, src, "function withheldReasonOf(")
	for _, needle := range []string{"row.withheld", `typeof row.withheld !== "string"`, "return null;", `return "";`} {
		if !strings.Contains(kind, needle) {
			t.Errorf("withheldReasonOf must separate absent, a reason word, and a malformed field; missing %q", needle)
		}
	}
	tomb := funcBody(t, src, "function tombstoneRow(")
	for _, needle := range []string{"chip-withheld", "row.started_at", "row.prompts", "withheldReason("} {
		if !strings.Contains(tomb, needle) {
			t.Errorf("a tombstone is date + prompt count + withheld chip + reason; missing %q", needle)
		}
	}
	for _, banned := range []string{"safeHref(", "row.summary", "row.first_prompt", "sessionView("} {
		if strings.Contains(tomb, banned) {
			t.Errorf("a tombstone must carry no link and no snippet; found %q", banned)
		}
	}
	// The reason is one of four words and reaches a CSS class name, so it is
	// allowlisted against an ARRAY — an object lookup answers yes for
	// "constructor", "toString" and "valueOf".
	if !strings.Contains(src, `var WITHHELD_REASONS = ["personal-safety", "security", "third-party", "beyond-intent"];`) {
		t.Error("the reason allowlist must be an array of exactly §6.3's four words")
	}
	got := promptsAssetStrings(t, src, "WITHHELD_REASONS")
	var want []string
	for _, r := range control.Reasons() {
		want = append(want, string(r))
	}
	if len(got) != len(want) {
		t.Fatalf("WITHHELD_REASONS has %d entries, want control.Reasons()'s %d: %v vs %v", len(got), len(want), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("WITHHELD_REASONS[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	const standing = "This session is on the record and its content is not published. The reason is the contributor's, from a fixed four-word vocabulary."
	if !strings.Contains(src, standing) {
		t.Errorf("ledgers.html must carry the tombstone standing line verbatim:\n%s", standing)
	}
	css := readAsset(t, "ledgers.css")
	for _, class := range []string{".chip-withheld", ".ps-row", ".ps-reason"} {
		if !strings.Contains(css, class) {
			t.Errorf("ledgers.css must style %s", class)
		}
	}
}

// TestPromptsPageNamesTheOmittedCount: an omitted session has no row at all,
// so the only honest thing the page can do is say how many there were. Named
// once, as a count, from the index's own totals — never derived from the row
// list, which is precisely the document omitted sessions are absent from.
func TestPromptsPageNamesTheOmittedCount(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	const sentence = " omitted entirely — only this count is published."
	if !strings.Contains(src, sentence) {
		t.Errorf("ledgers.html must name the omitted count verbatim:\n%s", sentence)
	}
	body := funcBody(t, src, "function omittedNodes(")
	// isNumber, because it is the one published figure with no row to check it
	// against: asText renders a non-empty string as itself, so an omitted count
	// of "hundreds" would print as a published count rather than as a corpus
	// this page could not read.
	for _, needle := range []string{"totals.omitted", "asText(", "sessionsWord(", "isNumber(", "emDash()"} {
		if !strings.Contains(body, needle) {
			t.Errorf("the omitted line must come from the index's own totals, as a number; missing %q", needle)
		}
	}
	if got := strings.Count(src, sentence); got != 1 {
		t.Errorf("the omitted count is named %d times, want exactly 1", got)
	}
}

// TestPromptsPageNamesTheSecurityReviewedCount: `reviewed` is the mandatory
// crown-jewel sweep's escape hatch — a session it flagged and the contributor
// published anyway. The count is on the wire so the hatch carries the same
// honesty mechanism the personal budget does; a page that never renders it
// makes a flagged-and-published session byte-identical to one never flagged.
func TestPromptsPageNamesTheSecurityReviewedCount(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	const sentence = " flagged by the security sweep and published after review."
	if !strings.Contains(src, sentence) {
		t.Errorf("ledgers.html must name the security-reviewed count verbatim:\n%s", sentence)
	}
	body := funcBody(t, src, "function reviewedNodes(")
	// isNumber for omittedNodes' reason: this is a published figure the reader
	// cannot recount off the rows, so a non-number must render as emDash()
	// rather than print itself as though it were a count.
	for _, needle := range []string{"totals.security_reviewed", "asText(", "sessionsWord(", "isNumber(", "emDash()"} {
		if !strings.Contains(body, needle) {
			t.Errorf("the security-reviewed line must come from the index's own totals, as a number; missing %q", needle)
		}
	}
	if got := strings.Count(src, sentence); got != 1 {
		t.Errorf("the security-reviewed count is named %d times, want exactly 1", got)
	}
	if !strings.Contains(funcBody(t, src, "function promptsSessionNodes("), "reviewedNodes(") {
		t.Error("promptsSessionNodes must render the security-reviewed line beside the omitted one")
	}
	if !strings.Contains(readAsset(t, "ledgers.css"), ".reviewed") {
		t.Error("ledgers.css must style .reviewed")
	}
}

// TestPromptsPageShowsWhyFromThePayload is ruling 13 in test form: §6.2 wants a
// published per-category reason, and a reason that ships inside a binary is not
// published. The note and the why map are rendered from index.json as text
// nodes, and NOT ONE of those strings appears in this asset — the same argument
// Plan 3 made for carbon's not_counted, held here against fourteen reasons.
func TestPromptsPageShowsWhyFromThePayload(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	body := funcBody(t, src, "function promptsHonestyNodes(")
	for _, needle := range []string{"index.note", "index.why", "asText("} {
		if !strings.Contains(body, needle) {
			t.Errorf("the honesty block must render the index's own note and why map; missing %q", needle)
		}
	}
	why := funcBody(t, src, "function promptsWhyList(")
	for _, needle := range []string{"Object.keys(", "asText(", `"dt"`, `"dd"`} {
		if !strings.Contains(why, needle) {
			t.Errorf("the why map must render as a definition list of text nodes; missing %q", needle)
		}
	}
	for c, reason := range redact.Why {
		if strings.Contains(src, reason) {
			t.Errorf("the reason for %q is published in index.json, not in this asset; found it in ledgers.html", c)
		}
	}
	if strings.Contains(src, prompts.Note) {
		t.Error("the corpus note is published in index.json, not in this asset")
	}
}

// TestPromptsPageShowsEveryRedactionCategory: the strip renders every category
// the entry published, zeros included, so the contributor's personal budget is
// visible beside the mechanical categories exactly as §6.3 intends. The counts
// come from the entry's own map — this asset carries no category count of its
// own — and the marker vocabulary it does carry is pinned to the package that
// defines it.
func TestPromptsPageShowsEveryRedactionCategory(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	body := funcBody(t, src, "function promptsRedactionNodes(")
	for _, needle := range []string{"payload.redacted", "Object.keys(", "promptsRedacted("} {
		if !strings.Contains(body, needle) {
			t.Errorf("the redaction strip must render every key of the entry's own map; missing %q", needle)
		}
	}
	// Zeros are the point of the strip: a category filtered out because it is
	// zero would make a corpus with no personal redactions look like one that
	// does not have the budget at all.
	for _, banned := range []string{"> 0", "!== 0"} {
		if strings.Contains(body, banned) {
			t.Errorf("the redaction strip must include zeros; found a filter %q", banned)
		}
	}
	got := promptsAssetStrings(t, src, "REDACTION_CATEGORIES")
	var want []string
	for _, c := range redact.Categories() {
		want = append(want, string(c))
	}
	if len(got) != len(want) {
		t.Fatalf("REDACTION_CATEGORIES has %d entries, want redact.Categories()'s %d: %v vs %v", len(got), len(want), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("REDACTION_CATEGORIES[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// TestPromptsPageRendersMarkersAsTextNodes: a ⟦redacted: …⟧ marker is the one
// piece of published prose this page interprets, and it interprets it by
// WALKING THE TEXT — indexOf and slice, text node either side — never by
// building markup out of a string a human typed. A marker naming a category
// the redactor does not publish is not a marker at all: it stays plain text,
// so material wearing a costume is shown as exactly what it is.
func TestPromptsPageRendersMarkersAsTextNodes(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	body := funcBody(t, src, "function markerNodes(")
	for _, needle := range []string{"indexOf(", "slice(", "createTextNode(", "REDACTION_CATEGORIES.indexOf("} {
		if !strings.Contains(body, needle) {
			t.Errorf("markerNodes must split published text by walking it; missing %q", needle)
		}
	}
	// The walk is BOUNDED. A closer is looked for inside a MAX_MARK_NAME
	// window, not down the rest of the string: unbounded, an opener with no
	// closer after it rescans to end-of-string once per opener, and a 4 MiB
	// session turn made of nothing but openers freezes the tab for eleven
	// seconds. Measured on the shipped bytes; the repo has no JS runner, so the
	// constant and the window are pinned by grep.
	if !strings.Contains(body, "MAX_MARK_NAME") {
		t.Error("markerNodes must bound how far past an opener it will look for a closer")
	}
	if !strings.Contains(body, "at = open + MARK_OPEN.length;") {
		t.Error("a window with no closer means THIS opener is not a marker: the walk must step past it, never stop")
	}
	m := regexp.MustCompile(`var MAX_MARK_NAME = (\d+);`).FindStringSubmatch(src)
	if m == nil {
		t.Fatal("ledgers.html: no `var MAX_MARK_NAME = <n>;` literal found")
	}
	bound, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatalf("MAX_MARK_NAME literal %q: %v", m[1], err)
	}
	// Wide enough for every published category — a bound that clipped a real
	// marker would silently render a redaction as prose — and small enough to
	// be a bound at all.
	for _, c := range redact.Categories() {
		if len(string(c)) > bound {
			t.Errorf("MAX_MARK_NAME = %d is shorter than the published category %q (%d)", bound, c, len(string(c)))
		}
	}
	if bound > 64 {
		t.Errorf("MAX_MARK_NAME = %d is too wide to bound the scan", bound)
	}
	tok := funcBody(t, src, "function redactionToken(")
	if !strings.Contains(tok, ".title = ") {
		t.Error("a marker token must carry its category as a title, so a reader sees what was removed")
	}
	// The marker's own bytes, pinned against the package that writes them —
	// split out of a real marker rather than retyped, so a change to the
	// brackets on either side fails here instead of silently rendering the
	// redactor's output as ordinary prose.
	mark := redact.Mark(redact.Personal)
	head, tail, ok := strings.Cut(mark, string(redact.Personal))
	if !ok {
		t.Fatalf("redact.Mark(%q) = %q does not contain the category", redact.Personal, mark)
	}
	if !strings.Contains(src, `var MARK_OPEN = "`+head+`";`) {
		t.Errorf("MARK_OPEN must be the redactor's own marker opener %q (from %q)", head, mark)
	}
	if !strings.Contains(src, `var MARK_CLOSE = "`+tail+`";`) {
		t.Errorf("MARK_CLOSE must be the redactor's own marker closer %q (from %q)", tail, mark)
	}
	// Both halves of a turn go through it: a gist is machine-written from
	// redacted text and carries markers of its own.
	turn := funcBody(t, src, "function turnNode(")
	if got := strings.Count(turn, "markerNodes("); got != 2 {
		t.Errorf("turnNode calls markerNodes %d times, want 2 — a user's prompt and an assistant's gist both carry markers", got)
	}
}

// TestPromptsPageNeverLoadsARemoteImage: Plan 3's assertion, re-run because
// this page's material makes it load-bearing again — a human's prompt can
// contain an image URL, and a page that drew it would hand every reader's
// address to whatever host the prompt named.
func TestPromptsPageNeverLoadsARemoteImage(t *testing.T) {
	for _, name := range []string{"ledgers.html", "ledgers.css"} {
		src := readAsset(t, name)
		for _, banned := range []string{
			"<img", "createElement(\"img\")", "createElement('img')", "new Image",
			"background-image", "list-style-image", "<picture", "srcset", "<svg",
		} {
			if strings.Contains(src, banned) {
				t.Errorf("%s must never load or draw an image; found %q", name, banned)
			}
		}
		srcAssign := regexp.MustCompile(`\.src\s*=[^=]`)
		if found := srcAssign.FindAllStringIndex(src, -1); len(found) != 0 {
			t.Errorf("%s assigns .src %d times, want 0 — nothing on this page loads a resource by URL", name, len(found))
		}
	}
}

// TestPromptsPageLinksThroughSafeHref: a session summary is machine-written
// from a human's prompts and may end in a repository URL. That URL becomes
// clickable the one way anything on this page does — safeHref — and the rest
// of the sentence stays text. Nothing else in the view builds a link out of
// published prose.
func TestPromptsPageLinksThroughSafeHref(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	body := funcBody(t, src, "function summaryNodes(")
	for _, needle := range []string{"safeHref(", "markerNodes(", "lastIndexOf("} {
		if !strings.Contains(body, needle) {
			t.Errorf("a summary's trailing URL must go through safeHref and the rest stay text; missing %q", needle)
		}
	}
	if !strings.Contains(body, `"://"`) {
		t.Error("only a token spelling a scheme of its own is offered to safeHref — a bare path must stay text")
	}
}

// TestKeyOKUnchangedByPromptsRenderer is the plan's strongest claim about this
// task, kept as bytes: the largest feed CARLOS publishes reads a map of shas
// three fetches deep, and the guard system absorbed it WITHOUT WIDENING.
// CHAIN_KEY_RE already allowed a bare 64-hex tail and keyOK already allowed
// blobs/, because Plan 2 drew the boundary in the right place. A future
// renderer that needs a wider key must argue for it in a diff a reviewer can
// see, which is what this test makes unavoidable.
func TestKeyOKUnchangedByPromptsRenderer(t *testing.T) {
	src := readAsset(t, "ledgers.html")
	const chainKeyRE = `  var CHAIN_KEY_RE = /^ledgers\/[A-Za-z0-9][A-Za-z0-9-]{0,63}\/[A-Za-z0-9][A-Za-z0-9-]{0,63}\/[a-z0-9][a-z0-9-]{0,63}\/(entries|blobs)\/[A-Za-z0-9_-][A-Za-z0-9._-]{0,127}$/;`
	if !strings.Contains(src, chainKeyRE) {
		t.Errorf("CHAIN_KEY_RE has changed. The prompts renderer needed no widening; Plan 2's declaration is:\n%s", chainKeyRE)
	}
	const keyOK = `  function keyOK(key, ctx) {
    if (typeof key !== "string" || !CHAIN_KEY_RE.test(key)) {
      return false;
    }
    var base = "ledgers/" + ctx.sqid + "/" + ctx.app + "/" + ctx.ledger + "/";
    return key.indexOf(base + "entries/") === 0 || key.indexOf(base + "blobs/") === 0;
  }`
	if !strings.Contains(src, keyOK) {
		t.Errorf("keyOK has changed. The prompts renderer needed no widening; Plan 2's function is:\n%s", keyOK)
	}
	// And pathForKey is still the one door a key goes through.
	if got := strings.Count(src, `"/" + key`); got != 1 {
		t.Errorf(`ledgers.html turns a key into a path %d times, want exactly 1 (inside pathForKey)`, got)
	}
}
