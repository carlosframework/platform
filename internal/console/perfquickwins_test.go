package console

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// manifestRequests records the HTTP methods of the S3 requests that name one
// key, from the fake's request hook.
type manifestRequests struct {
	mu      sync.Mutex
	methods []string
}

func recordKeyRequests(lat *perfLatency, key string) *manifestRequests {
	m := &manifestRequests{}
	lat.Fake().OnRequest(func(r *http.Request) (int, <-chan struct{}) {
		if strings.Contains(r.URL.Path, key) {
			m.mu.Lock()
			m.methods = append(m.methods, r.Method)
			m.mu.Unlock()
		}
		return 0, nil
	})
	return m
}

func (m *manifestRequests) count(method string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, k := range m.methods {
		if k == method {
			n++
		}
	}
	return n
}

// TestAccountManifestCheckedOncePerProcess: once the account manifest is
// known to exist (read, or written by the backfill), later app tab views in
// this process do not ask the bucket again.
func TestAccountManifestCheckedOncePerProcess(t *testing.T) {
	t.Run("existing manifest is read once", func(t *testing.T) {
		fx, lat := newPerfFixture(t)
		c := signInPaul(t, fx)
		key := AccountManifestKey(fx.sqid)
		if err := WriteAccountManifest(context.Background(), fx.rel, OpsAccountID, fx.sqid, "ops", time.Now()); err != nil {
			t.Fatal(err)
		}
		reqs := recordKeyRequests(lat, key)
		for range 2 {
			if status, _, body := get(t, c, fx.u("/apps/kass/activity")); status != http.StatusOK {
				t.Fatalf("activity = %d:\n%s", status, body)
			}
		}
		if got := reqs.count(http.MethodGet); got != 1 {
			t.Errorf("account.json read %d times across two views, want 1", got)
		}
		if got := reqs.count(http.MethodPut); got != 0 {
			t.Errorf("account.json written %d times, want 0", got)
		}
	})
	t.Run("backfilled manifest is not read again", func(t *testing.T) {
		fx, lat := newPerfFixture(t)
		c := signInPaul(t, fx)
		key := AccountManifestKey(fx.sqid)
		if err := fx.rel.Delete(context.Background(), key); err != nil {
			t.Fatal(err)
		}
		reqs := recordKeyRequests(lat, key)
		if status, _, body := get(t, c, fx.u("/apps/kass/activity")); status != http.StatusOK {
			t.Fatalf("activity = %d:\n%s", status, body)
		}
		gets, puts := reqs.count(http.MethodGet), reqs.count(http.MethodPut)
		if puts != 1 {
			t.Errorf("first view wrote account.json %d times, want 1", puts)
		}
		if status, _, body := get(t, c, fx.u("/apps/kass/activity")); status != http.StatusOK {
			t.Fatalf("activity = %d:\n%s", status, body)
		}
		if g, p := reqs.count(http.MethodGet), reqs.count(http.MethodPut); g != gets || p != puts {
			t.Errorf("second view touched account.json (reads %d -> %d, writes %d -> %d), want nothing", gets, g, puts, p)
		}
	})
}

// s3Recorder records every S3 request the fake answers: an object request's
// method and key, or a listing's prefix.
type s3Recorder struct {
	mu   sync.Mutex
	reqs []s3Req
}

type s3Req struct {
	Method string
	Key    string // "" for a listing
	Prefix string // a listing's prefix
	Token  string // a listing's continuation token: "" on its first page
	// IfNoneMatch is a conditional read's ETag, "" for a plain one.
	IfNoneMatch string
	// At is when the fake answered it, after its delay.
	At time.Time
}

// recordS3 installs the recorder as the fake's request hook; fail, when
// non-nil, answers the requests it names with a 403 (which the SDK does
// not retry).
func recordS3(lat *perfLatency, fail func(s3Req) bool) *s3Recorder {
	rec := &s3Recorder{}
	lat.Fake().OnRequest(func(r *http.Request) (int, <-chan struct{}) {
		_, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		q := s3Req{Method: r.Method, Key: key, IfNoneMatch: r.Header.Get("If-None-Match"), At: time.Now()}
		if key == "" {
			q.Prefix = r.URL.Query().Get("prefix")
			q.Token = r.URL.Query().Get("continuation-token")
		}
		rec.mu.Lock()
		rec.reqs = append(rec.reqs, q)
		rec.mu.Unlock()
		if fail != nil && fail(q) {
			return http.StatusForbidden, nil
		}
		return 0, nil
	})
	return rec
}

func (rec *s3Recorder) reset() {
	rec.mu.Lock()
	rec.reqs = nil
	rec.mu.Unlock()
}

// listings counts the listings of exactly prefix.
func (rec *s3Recorder) listings(prefix string) int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	n := 0
	for _, q := range rec.reqs {
		if q.Key == "" && q.Prefix == prefix {
			n++
		}
	}
	return n
}

// touching counts the requests that name a key or listing under prefix.
func (rec *s3Recorder) touching(prefix string) int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	n := 0
	for _, q := range rec.reqs {
		if strings.HasPrefix(q.Key, prefix) || (q.Key == "" && strings.HasPrefix(q.Prefix, prefix)) {
			n++
		}
	}
	return n
}

func (rec *s3Recorder) all() []s3Req {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return slices.Clone(rec.reqs)
}

// TestInstancePageLoadsBoxesOnce: the instance page's three box readers
// (layout, rollout join, updates) share one read of the platform's box
// reports and one of each fleet's.
func TestInstancePageLoadsBoxesOnce(t *testing.T) {
	fx, lat := newPerfFixture(t)
	c := signInPaul(t, fx)
	u := fx.u("/apps/kass/instances/kass.carlosapp.dev")
	if status, _, body := get(t, c, u); status != http.StatusOK {
		t.Fatalf("instance page = %d:\n%s", status, body)
	}
	// One load's listings of each prefix: the platform store may list
	// twice in one load (ListMod, then List), a fleet's prefix store once.
	rec := recordS3(lat, nil)
	once := map[string]int{}
	for _, prefix := range []string{"", "fleets/fleet-a/"} {
		if _, _, err := fx.srv.loadBoxes(context.Background(), fx.srv.cfg.Releases, prefix); err != nil {
			t.Fatal(err)
		}
		once[prefix+"status/boxes/"] = rec.listings(prefix + "status/boxes/")
	}
	rec.reset()
	if status, _, body := get(t, c, u); status != http.StatusOK {
		t.Fatalf("instance page = %d:\n%s", status, body)
	}
	for prefix, want := range once {
		if got := rec.listings(prefix); got != want {
			t.Errorf("%s listed %d times in one view, want %d, one load's (requests: %v)", prefix, got, want, rec.all())
		}
	}
}

// TestRunningTabReadsEdgesOnce: the Running tab's region note and its
// app default share one read of the edges files.
func TestRunningTabReadsEdgesOnce(t *testing.T) {
	fx, lat := newPerfFixture(t)
	c := signInPaul(t, fx)
	u := fx.u("/apps/kass/instances")
	if status, _, body := get(t, c, u); status != http.StatusOK {
		t.Fatalf("running = %d:\n%s", status, body)
	}
	rec := recordS3(lat, nil)
	if status, _, body := get(t, c, u); status != http.StatusOK {
		t.Fatalf("running = %d:\n%s", status, body)
	}
	if got := rec.listings("control/edges/"); got != 1 {
		t.Errorf("control/edges/ listed %d times in one view, want 1 (requests: %v)", got, rec.all())
	}
}

// TestRequestMemoKeepsBoxCompleteness: a box report that will not read
// leaves the listing partial, and the memo hands the second reader in the
// request the same partial answer, without asking the bucket again.
func TestRequestMemoKeepsBoxCompleteness(t *testing.T) {
	fx, lat := newPerfFixture(t)
	rec := recordS3(lat, func(q s3Req) bool { return q.Key == "status/boxes/box-a.json" })
	ctx := withReqMemo(context.Background())
	first, complete, err := fx.srv.loadBoxes(ctx, fx.srv.cfg.Releases, "")
	if err != nil {
		t.Fatal(err)
	}
	if complete {
		t.Error("first read: complete with box-a's report unreadable, want partial")
	}
	n := len(rec.all())
	second, complete, err := fx.srv.loadBoxes(ctx, fx.srv.cfg.Releases, "")
	if err != nil {
		t.Fatal(err)
	}
	if complete {
		t.Error("second read: complete with box-a's report unreadable, want partial")
	}
	if got := len(rec.all()); got != n {
		t.Errorf("second read made %d S3 requests, want none", got-n)
	}
	labels := func(bs []status.Box) []string {
		var out []string
		for _, b := range bs {
			out = append(out, b.Label)
		}
		return out
	}
	if !slices.Equal(labels(first), labels(second)) || !slices.Contains(labels(first), "box-b") || slices.Contains(labels(first), "box-a") {
		t.Errorf("boxes: first %v, second %v; want both [box-b]", labels(first), labels(second))
	}
	// Without a memo every call reads again.
	n = len(rec.all())
	if _, complete, _ := fx.srv.loadBoxes(context.Background(), fx.srv.cfg.Releases, ""); complete {
		t.Error("unmemoized read: complete, want partial")
	}
	if len(rec.all()) == n {
		t.Error("a read with no memo in its context made no S3 request")
	}
}

// TestLogsHostPickerReadsNoRecords: the Logs tab's host picker takes the
// records' hosts from the page's cached record read, not a read of its own.
func TestLogsHostPickerReadsNoRecords(t *testing.T) {
	fx, lat := newPerfFixture(t)
	c := signInPaul(t, fx)
	ctx := context.Background()
	hosts := []string{"one.kass.carlosapp.dev", "two.kass.carlosapp.dev", "three.kass.carlosapp.dev"}
	for _, h := range hosts {
		rec := provision.Record{Schema: 1, Host: h, App: "kass", Account: fx.sqid, Channel: "stable", Region: "ie",
			CreatedAt: time.Now(), CreatedBy: "paul@keymail.dev", Slug: strings.Split(h, ".")[0]}
		if err := provision.CreateRecord(ctx, fx.rel, rec); err != nil {
			t.Fatal(err)
		}
	}
	u := fx.u("/apps/kass/logs")
	if status, _, body := get(t, c, u); status != http.StatusOK {
		t.Fatalf("logs = %d:\n%s", status, body)
	}
	rec := recordS3(lat, nil)
	status, _, body := get(t, c, u)
	if status != http.StatusOK {
		t.Fatalf("logs = %d:\n%s", status, body)
	}
	if got := rec.touching(provision.RecordsPrefix(fx.sqid, "kass")); got != 0 {
		t.Errorf("a warm Logs view made %d requests for instance records, want 0 (requests: %v)", got, rec.all())
	}
	for _, h := range hosts {
		if !strings.Contains(body, `<option value="`+h+`"`) {
			t.Errorf("the host picker has no %s", h)
		}
	}
}

// TestReqMemoOnlyOnViews: memoize with no memo in the context loads every
// time; registerRoute installs a whole memo for GET and HEAD requests only,
// and a write door's memo holds the edges snapshot and box reports alone.
func TestReqMemoOnlyOnViews(t *testing.T) {
	loads := 0
	load := func() (int, error) { loads++; return loads, nil }
	for range 2 {
		if _, err := memoize(context.Background(), "k", load); err != nil {
			t.Fatal(err)
		}
	}
	if loads != 2 {
		t.Errorf("with no memo: %d loads for two calls, want 2", loads)
	}
	ctx := withReqMemo(context.Background())
	loads = 0
	a, _ := memoize(ctx, "k", load)
	b, _ := memoize(ctx, "k", load)
	if loads != 1 || a != b {
		t.Errorf("with a memo: %d loads, values %d and %d; want 1 load and one value", loads, a, b)
	}
	errs := 0
	failing := func() (int, error) { errs++; return 0, errors.New("unreadable") }
	_, e1 := memoize(ctx, "bad", failing)
	_, e2 := memoize(ctx, "bad", failing)
	if errs != 1 || e1 == nil || e2 == nil {
		t.Errorf("a failed load: %d loads, errors %v and %v; want 1 load and its error twice", errs, e1, e2)
	}

	// A view holds every key; a write door holds only the live edges
	// snapshot and the box reports (withWriteMemo, console-slow-writes),
	// which boxes write and the console never does: a record, a manifest
	// or anything else a door may write is read afresh each time it asks.
	for _, tc := range []struct {
		pattern, method string
		view            bool
	}{
		{"POST /x", http.MethodPost, false},
		{"GET /x", http.MethodGet, true},
		{"GET /x", http.MethodHead, true},
		{"/x", http.MethodGet, true},
		{"/x", http.MethodPost, false},
		{"/x", http.MethodDelete, false},
	} {
		t.Run(tc.method+" "+tc.pattern, func(t *testing.T) {
			s := &Server{mux: http.NewServeMux()}
			held := map[string]bool{}
			s.registerRoute(routeDecl{Pattern: tc.pattern}, func(w http.ResponseWriter, r *http.Request) {
				for _, key := range []string{"edges", boxesMemoKey(""), boxesMemoKey("fleets/f/"), "instances-manifest:bab/kass", "k"} {
					held[key] = memoOf(r.Context(), key) != nil
				}
			})
			s.mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(tc.method, "/x", nil))
			for key, got := range held {
				want := tc.view || key == "edges" || strings.HasPrefix(key, "boxes:")
				if got != want {
					t.Errorf("memo holds %q: %v, want %v", key, got, want)
				}
			}
			if len(held) != 5 {
				t.Errorf("the handler saw %d keys, want 5", len(held))
			}
		})
	}
	// A write door's memo loads a key it does not hold every time.
	wctx := withWriteMemo(context.Background())
	loads = 0
	memoize(wctx, "instances-manifest:bab/kass", load)
	memoize(wctx, "instances-manifest:bab/kass", load)
	if loads != 2 {
		t.Errorf("a write memo loaded a key it does not hold %d times in two asks, want 2", loads)
	}
	loads = 0
	memoize(wctx, "edges", load)
	memoize(wctx, "edges", load)
	if loads != 1 {
		t.Errorf("a write memo loaded the edges snapshot %d times in two asks, want 1", loads)
	}
}

// settingsGroup names which settings read a request belongs to, from the
// key it names or the prefix it lists. "" is anything else (the app-tab
// frame, the swap policy, the manifest).
func settingsGroup(q s3Req) string {
	name := q.Key
	if name == "" {
		name = q.Prefix
	}
	switch {
	case strings.Contains(name, "status/boxes/"):
		return "boxes"
	case strings.Contains(name, "control/cert-warm/"):
		return "cert-warm"
	case strings.Contains(name, "/instances/"):
		return "instances"
	case strings.Contains(name, "/environments/"):
		return "environments"
	case strings.Contains(name, "/stores/"), strings.HasSuffix(name, "/store.json"):
		return "stores"
	case strings.Contains(name, "/senders/"), strings.HasSuffix(name, "/email.json"):
		return "mail"
	case strings.HasSuffix(name, "/features.json"):
		return "features"
	}
	return ""
}

// TestSettingsSectionReadsOnlyItsOwn: a settings section's view asks the
// bucket only for what it shows, and still shows all of it.
func TestSettingsSectionReadsOnlyItsOwn(t *testing.T) {
	for _, tc := range []struct {
		section string
		path    string
		allowed []string // read groups the section may touch
		want    []string // what the rendered page must carry
	}{
		{"general", "/apps/kass/settings", nil,
			[]string{"<h2>About kass</h2>", "Renaming: ", swapCopy.Heading}},
		{"environments", "/apps/kass/settings/environments", []string{"environments", "stores"},
			[]string{`<h3 class="envhead">staging</h3>`, `<h3 class="envhead">production</h3>`, `<code class="envvar-name">APP_ORIGIN</code>`, `<code class="envvar-name">API_KEY</code>`, "carlos-"}},
		{"storage", "/apps/kass/settings/storage", []string{"stores"},
			[]string{"Object storage &mdash; staging environment", "Object storage &mdash; production environment", "<code>CARLOS_STORE_*</code>"}},
		{"email", "/apps/kass/settings/email", []string{"mail"},
			[]string{"hi@shop.example.com", "shop.example.com", "AKIAEXAMPLE"}},
		{"features", "/apps/kass/settings/features", []string{"features"},
			[]string{"checkout", "beta"}},
	} {
		t.Run(tc.section, func(t *testing.T) {
			fx, lat := newPerfFixture(t)
			c := signInPaul(t, fx)
			if status, _, body := get(t, c, fx.u(tc.path)); status != http.StatusOK {
				t.Fatalf("%s = %d:\n%s", tc.path, status, body)
			}
			rec := recordS3(lat, nil)
			status, _, body := get(t, c, fx.u(tc.path))
			if status != http.StatusOK {
				t.Fatalf("%s = %d:\n%s", tc.path, status, body)
			}
			for _, q := range rec.all() {
				if g := settingsGroup(q); g != "" && !slices.Contains(tc.allowed, g) {
					t.Errorf("%s read %s (%+v), which it does not show", tc.section, g, q)
				}
			}
			for _, w := range tc.want {
				if !strings.Contains(body, w) {
					t.Errorf("%s section lacks %q", tc.section, w)
				}
			}
		})
	}
}

// TestSettingsDomainsKeepsItsReads: the Domains section is the one that
// still reads claims, box reports, cert-warm records and instance records,
// and shows what they say.
func TestSettingsDomainsKeepsItsReads(t *testing.T) {
	fx, lat := newPerfFixture(t)
	c := signInPaul(t, fx)
	u := fx.u("/apps/kass/settings/domains")
	if status, _, body := get(t, c, u); status != http.StatusOK {
		t.Fatalf("domains = %d:\n%s", status, body)
	}
	rec := recordS3(lat, nil)
	status, _, body := get(t, c, u)
	if status != http.StatusOK {
		t.Fatalf("domains = %d:\n%s", status, body)
	}
	seen := map[string]bool{}
	for _, q := range rec.all() {
		seen[settingsGroup(q)] = true
	}
	for _, g := range []string{"boxes", "cert-warm", "instances"} {
		if !seen[g] {
			t.Errorf("domains did not read %s (requests: %v)", g, rec.all())
		}
	}
	for _, g := range []string{"environments", "stores", "mail", "features"} {
		if seen[g] {
			t.Errorf("domains read %s, which it does not show", g)
		}
	}
	for _, w := range []string{"shop.example.com", "kass.carlosapp.dev", "Password"} {
		if !strings.Contains(body, w) {
			t.Errorf("domains section lacks %q", w)
		}
	}
}

// TestSettingsStorageReadsEachStoreOnce: the Storage section reads each
// environment's store record one time, not once for an environment card and
// again for a storage card.
func TestSettingsStorageReadsEachStoreOnce(t *testing.T) {
	fx, lat := newPerfFixture(t)
	c := signInPaul(t, fx)
	u := fx.u("/apps/kass/settings/storage")
	if status, _, body := get(t, c, u); status != http.StatusOK {
		t.Fatalf("storage = %d:\n%s", status, body)
	}
	rec := recordS3(lat, nil)
	if status, _, body := get(t, c, u); status != http.StatusOK {
		t.Fatalf("storage = %d:\n%s", status, body)
	}
	acct := fx.sqid
	for _, env := range []string{"staging", "production"} {
		key := objstore.KeyIn(acct, "kass", env)
		n := 0
		for _, q := range rec.all() {
			if q.Key == key {
				n++
			}
		}
		if n != 1 {
			t.Errorf("store record of %s requested %d times, want 1 (requests: %v)", env, n, rec.all())
		}
	}
}

// pagedStore answers the bounded listing and records how it is asked;
// listOnly (below) is the same store without it.
type pagedStore struct {
	release.Store
	limits []int
	lists  int
}

func (p *pagedStore) List(ctx context.Context, prefix string) ([]string, error) {
	p.lists++
	return p.Store.List(ctx, prefix)
}

func (p *pagedStore) ListPage(ctx context.Context, prefix, after string, limit int) ([]string, error) {
	p.limits = append(p.limits, limit)
	return p.Store.(release.PageLister).ListPage(ctx, prefix, after, limit)
}

type listOnly struct {
	release.Store
	lists int
}

func (l *listOnly) List(ctx context.Context, prefix string) ([]string, error) {
	l.lists++
	return l.Store.List(ctx, prefix)
}

// TestAppDeployEmptyAsksForOneKey: the emptiness check wants one key per
// prefix, so it asks for one when the store can page, and lists when not.
func TestAppDeployEmptyAsksForOneKey(t *testing.T) {
	seed := func(t *testing.T, key string) release.Store {
		st := release.NewDirStore(t.TempDir())
		if key != "" {
			if _, err := st.Put(context.Background(), key, []byte("x"), ""); err != nil {
				t.Fatal(err)
			}
		}
		return st
	}
	cases := []struct {
		name  string
		key   string
		empty bool
		calls int // prefixes asked before the answer
	}{
		{"nothing under either prefix", "", true, 2},
		{"a key under the account prefix", release.AppPrefix("bab", "shop") + "releases/v1/manifest.json", false, 1},
		{"a key under the legacy prefix", release.LegacyAppPrefix("shop") + "releases/v1/manifest.json", false, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ps := &pagedStore{Store: seed(t, tc.key)}
			s := &Server{}
			s.cfg.Releases = ps
			empty, err := s.appDeployEmpty(context.Background(), "bab", "shop")
			if err != nil || empty != tc.empty {
				t.Fatalf("paged: empty %v err %v, want %v", empty, err, tc.empty)
			}
			if ps.lists != 0 {
				t.Errorf("paged: List called %d times, want 0", ps.lists)
			}
			if len(ps.limits) != tc.calls {
				t.Fatalf("paged: ListPage called %d times, want %d", len(ps.limits), tc.calls)
			}
			for _, l := range ps.limits {
				if l != 1 {
					t.Errorf("paged: ListPage limit %d, want 1", l)
				}
			}

			lo := &listOnly{Store: seed(t, tc.key)}
			s.cfg.Releases = lo
			empty, err = s.appDeployEmpty(context.Background(), "bab", "shop")
			if err != nil || empty != tc.empty {
				t.Fatalf("fallback: empty %v err %v, want %v", empty, err, tc.empty)
			}
			if lo.lists != tc.calls {
				t.Errorf("fallback: List called %d times, want %d", lo.lists, tc.calls)
			}
		})
	}
}

// TestAccountSettingsReadsNoAppTelemetryKey: the account settings page asks
// for the account's telemetry object and for no app-level key (an empty app
// name makes a key with "//" in it, which nothing writes).
func TestAccountSettingsReadsNoAppTelemetryKey(t *testing.T) {
	fx, lat := newPerfFixture(t)
	c := signInPaul(t, fx)
	if status, _, body := get(t, c, fx.u("/settings")); status != http.StatusOK {
		t.Fatalf("settings = %d:\n%s", status, body)
	}
	rec := recordS3(lat, nil)
	status, _, body := get(t, c, fx.u("/settings"))
	if status != http.StatusOK {
		t.Fatalf("settings = %d:\n%s", status, body)
	}
	for _, q := range rec.all() {
		if strings.Contains(q.Key, "//") || strings.Contains(q.Prefix, "//") {
			t.Errorf("account settings requested %+v, an app-level key with no app", q)
		}
	}
	if n := rec.touching("accounts/" + fx.sqid + "/telemetry.json"); n != 1 {
		t.Errorf("account telemetry requested %d times, want 1 (requests: %v)", n, rec.all())
	}
	for _, w := range []string{`action="`, "/errors/level", "/analytics/setting"} {
		if !strings.Contains(body, w) {
			t.Errorf("account settings lacks %q", w)
		}
	}
}

// TestAccountSettingsShowsAccountLevel: an Errors level and an analytics
// setting saved through the real account doors show on the account page,
// said to come from the account.
func TestAccountSettingsShowsAccountLevel(t *testing.T) {
	fx, _ := newPerfFixture(t)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)
	if status, _, body := postForm(t, c, fx.u("/errors/level"), url.Values{"csrf": {csrf}, "level": {"warn"}}); status != http.StatusSeeOther {
		t.Fatalf("errors level = %d:\n%s", status, body)
	}
	if status, _, body := postForm(t, c, fx.u("/analytics/setting"), url.Values{"csrf": {csrf}, "count": {"edge"}}); status != http.StatusSeeOther {
		t.Fatalf("analytics setting = %d:\n%s", status, body)
	}
	status, _, body := get(t, c, fx.u("/settings"))
	if status != http.StatusOK {
		t.Fatalf("settings = %d:\n%s", status, body)
	}
	for _, w := range []string{
		`<option value="warn" selected>`,
		"Currently warn, from the account",
		`<option value="edge" selected>`,
		"Currently edge, from the account",
	} {
		if !strings.Contains(body, w) {
			t.Errorf("account settings lacks %q:\n%s", w, body)
		}
	}
}
