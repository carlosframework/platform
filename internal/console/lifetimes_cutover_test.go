package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// ---- fixtures -------------------------------------------------------------

// lifetimesClock is the gate's controllable clock.
type lifetimesClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *lifetimesClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *lifetimesClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
	return c.t
}

// useLifetimesClock points the gate's clock at a fixed time for every server
// built after it, until the test ends.
func useLifetimesClock(t *testing.T) *lifetimesClock {
	t.Helper()
	c := &lifetimesClock{t: time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)}
	old := lifetimesNow
	lifetimesNow = c.Now
	t.Cleanup(func() { lifetimesNow = old })
	return c
}

const (
	ltApp   = "shop"
	ltOne   = "one.shop.example.com"
	ltOld   = "old.shop.example.com"
	ltFresh = "new.shop.example.com"
)

// lifetimesFx is a claims-off console with the app shop, instances enabled,
// a member's token and an operator's.
type lifetimesFx struct {
	fx       *consoleFixture
	clock    *lifetimesClock
	member   string
	operator string
}

func newLifetimesFx(t *testing.T) lifetimesFx {
	t.Helper()
	clock := useLifetimesClock(t)
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, ltApp, "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	enableInstances(t, fx, ltApp, provision.Manifest{Schema: 1, App: ltApp, Domain: "shop.example.com", Channel: "stable"})
	member := cliToken(t, fx, "alice@keymail.dev", "code-lifetimes-member")
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	operator := cliToken(t, fx, "paul@keymail.dev", "code-lifetimes-operator")
	if got := fx.srv.cutover.status().State; got != "before" {
		t.Fatalf("a console over a bucket with no marker starts %s, want before", got)
	}
	return lifetimesFx{fx: fx, clock: clock, member: member, operator: operator}
}

// cutover calls the door as token.
func (l lifetimesFx) cutover(t *testing.T, token string) (int, cutoverStatus, string) {
	t.Helper()
	code, _, body := rawReq(t, http.MethodPost, l.fx.ts.URL+lifetimesCutoverPath, token, "")
	var st cutoverStatus
	_ = json.Unmarshal([]byte(body), &st)
	return code, st, body
}

// legacyRecord writes a fieldless record of shop for host, as main does.
func legacyRecord(t *testing.T, st release.Store, host, channel string) {
	t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: strings.SplitN(host, ".", 2)[0], App: ltApp,
		Account: release.OpsAccount, Channel: channel, CreatedAt: time.Now().UTC()}
	if err := provision.CreateRecord(context.Background(), st, rec); err != nil {
		t.Fatal(err)
	}
}

// retiredSlot retires host's lifetime: its legacy body is now obsolete.
func retiredSlot(t *testing.T, st release.Store, host string) {
	t.Helper()
	slot := provision.HostIncarnation{Incarnation: 1, State: provision.SlotRetired, Account: release.OpsAccount, App: ltApp}
	if _, err := provision.WriteHostIncarnation(context.Background(), st, host, slot, ""); err != nil {
		t.Fatal(err)
	}
}

func rawRecord(t *testing.T, st release.Store, host string) []byte {
	t.Helper()
	b, _, err := st.Get(context.Background(), provision.RecordKey(release.OpsAccount, ltApp, host))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// bucketState is every key in st and its ETag.
func cutoverBucket(t *testing.T, st release.Store) map[string]string {
	t.Helper()
	keys, err := st.List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, k := range keys {
		_, etag, err := st.Get(context.Background(), k)
		if err != nil {
			t.Fatal(err)
		}
		out[k] = etag
	}
	return out
}

func cutoverErrorOf(body string) string {
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal([]byte(body), &e)
	return e.Error
}

// markerFaultStore fails every read of the marker while fail is set.
type markerFaultStore struct {
	release.Store
	fail atomic.Bool
}

func (m *markerFaultStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == lifetimesCutoverKey && m.fail.Load() {
		return nil, "", errors.New("the bucket did not answer")
	}
	return m.Store.Get(ctx, key)
}

func (m *markerFaultStore) DeleteIfMatch(ctx context.Context, key, etag string) error {
	return release.DeleteIfMatch(ctx, m.Store, key, etag)
}

// putPauses holds the nth Put of a key (1-based) in the fixture's bucket
// until released, through deletableStore's putHook.
type putPause struct {
	nth     int32
	n       atomic.Int32
	entered chan struct{}
	release chan struct{}
}

func pausePuts(t *testing.T, fx *consoleFixture, pauses map[string]*putPause) {
	t.Helper()
	ds, ok := fx.rel.(*deletableStore)
	if !ok {
		t.Fatal("the fixture's bucket is not a deletableStore")
	}
	for _, p := range pauses {
		p.entered, p.release = make(chan struct{}), make(chan struct{})
	}
	ds.putHook = func(_ context.Context, key string) {
		p := pauses[key]
		if p == nil || p.n.Add(1) != p.nth {
			return
		}
		close(p.entered)
		<-p.release
	}
	t.Cleanup(func() {
		for _, p := range pauses {
			select {
			case <-p.release:
			default:
				close(p.release)
			}
		}
	})
}

func waitForSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// ---- the door -------------------------------------------------------------

func TestCutoverDoorIsOperatorOnlyAndIdempotent(t *testing.T) {
	l := newLifetimesFx(t)
	want := canonicalNotFound(t)
	status, h, body := rawReq(t, http.MethodPost, l.fx.ts.URL+lifetimesCutoverPath, l.member, "")
	assertNotFound(t, "the cutover door for a member", want, status, h, body)
	if _, _, err := l.fx.rel.Get(context.Background(), lifetimesCutoverKey); err == nil {
		t.Fatal("a member's refused call wrote the marker")
	}

	at := l.clock.Now()
	code, st, body := l.cutover(t, l.operator)
	if code != http.StatusOK || st.State != "draining" || !st.At.Equal(at) || st.Pending != 0 {
		t.Fatalf("the operator's cutover = %d %s, want 200 draining at %v", code, body, at)
	}
	raw, etag, err := l.fx.rel.Get(context.Background(), lifetimesCutoverKey)
	if err != nil {
		t.Fatal(err)
	}
	var m cutoverMarker
	if err := json.Unmarshal(raw, &m); err != nil || !m.At.Equal(at) || m.By != "paul@keymail.dev" {
		t.Fatalf("marker = %s (%v), want at %v by paul", raw, err, at)
	}

	l.clock.Advance(5 * time.Second)
	code, st, body = l.cutover(t, l.operator)
	if code != http.StatusOK || st.State != "draining" || !st.At.Equal(at) {
		t.Fatalf("the second call = %d %s, want the same draining status", code, body)
	}
	if _, again, _ := l.fx.rel.Get(context.Background(), lifetimesCutoverKey); again != etag {
		t.Fatal("the second call rewrote the marker")
	}
	events, err := l.fx.st.Events(OpsAccountID, "platform", 50)
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, e := range events {
		if e.Action == "lifetimes-cutover" {
			rows = append(rows, e.Detail+" | "+e.Address)
		}
	}
	if len(rows) != 1 || rows[0] != "switched instance lifetimes on (cli) | paul@keymail.dev" {
		t.Fatalf("audit rows = %q, want one", rows)
	}

	l.fx.srv.cfg.HostClaim = true
	code, _, body = l.cutover(t, l.operator)
	l.fx.srv.cfg.HostClaim = false
	if code != http.StatusConflict || cutoverErrorOf(body) != msgLifetimesClaimsOn {
		t.Fatalf("on a host-claim console = %d %s, want 409", code, body)
	}

	// A marker that exists and cannot be read is never a success.
	u := newLifetimesFx(t)
	if _, err := u.fx.rel.Put(context.Background(), lifetimesCutoverKey, []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	code, _, body = u.cutover(t, u.operator)
	if code != http.StatusBadGateway || cutoverErrorOf(body) != msgLifetimesMarkerUnreadable {
		t.Fatalf("an unreadable marker = %d %s, want 502", code, body)
	}
	u.clock.Advance(10 * time.Minute)
	u.fx.srv.lifetimesWatchOnce(context.Background())
	if got := u.fx.srv.cutover.status().State; got != "draining" {
		t.Fatalf("with an unreadable marker the state is %s, want draining (and never on)", got)
	}
}

// ---- the states -----------------------------------------------------------

func TestCutoverStates(t *testing.T) {
	t.Run("unknown at start refuses every door", func(t *testing.T) {
		useLifetimesClock(t)
		st, err := Open(filepath.Join(t.TempDir(), "console.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		rel := &markerFaultStore{Store: release.NewDirStore(t.TempDir())}
		rel.fail.Store(true)
		srv, err := NewServer(Config{Releases: rel}, st)
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(srv)
		t.Cleanup(ts.Close)
		for _, c := range []struct{ method, path string }{
			{http.MethodGet, "/api/cli/apps/bab/shop/instances"},
			{http.MethodGet, "/api/cli/apps/bab/shop/instances/" + ltOne},
			{http.MethodPost, "/api/cli/apps/bab/shop/instances"},
			{http.MethodDelete, "/api/cli/apps/bab/shop/instances/" + ltOne},
		} {
			code, _, body := rawReq(t, c.method, ts.URL+c.path, "", "")
			if code != http.StatusServiceUnavailable || cutoverErrorOf(body) != msgLifetimesStarting {
				t.Errorf("%s %s while unknown = %d %s, want 503 starting", c.method, c.path, code, body)
			}
		}
		code, _, body := rawReq(t, http.MethodGet, ts.URL+"/a/bab/apps/shop", "", "")
		if code != http.StatusServiceUnavailable || strings.TrimSpace(body) != msgLifetimesStarting {
			t.Errorf("a page while unknown = %d %q, want 503 starting", code, body)
		}
		srv.lifetimesWatchOnce(context.Background())
		if got := srv.cutover.status().State; got != "unknown" {
			t.Fatalf("a failed read leaves %s, want unknown", got)
		}
		rel.fail.Store(false)
		srv.lifetimesWatchOnce(context.Background())
		if got := srv.cutover.status().State; got != "before" {
			t.Fatalf("an absent marker read = %s, want before", got)
		}
		if code, _, _ := rawReq(t, http.MethodGet, ts.URL+"/api/cli/apps/bab/shop/instances", "", ""); code != http.StatusUnauthorized {
			t.Fatalf("before, a request reaches its handler: got %d, want its 401", code)
		}
	})

	t.Run("marker, drain, settle, latched", func(t *testing.T) {
		l := newLifetimesFx(t)
		at := l.clock.Now()
		if code, st, body := l.cutover(t, l.operator); code != http.StatusOK || st.State != "draining" {
			t.Fatalf("cutover = %d %s", code, body)
		}
		code, _, body := rawReq(t, http.MethodPost, instancesURL(l.fx, "bab", ltApp), l.member, `{"host":"new.shop.example.com"}`)
		if code != http.StatusServiceUnavailable || cutoverErrorOf(body) != msgLifetimesDraining {
			t.Fatalf("a create once the marker is written = %d %s, want 503 draining", code, body)
		}
		l.clock.Advance(lifetimeSettle - time.Second)
		l.fx.srv.lifetimesWatchOnce(context.Background())
		if got := l.fx.srv.cutover.status().State; got != "draining" {
			t.Fatalf("59 s after the marker = %s, want draining", got)
		}
		l.clock.Advance(time.Second)
		l.fx.srv.lifetimesWatchOnce(context.Background())
		st := l.fx.srv.cutover.status()
		if st.State != "on" || !st.At.Equal(at.Add(lifetimeSettle)) || !l.fx.srv.lifetimesOn() {
			t.Fatalf("60 s after the marker = %+v, want on", st)
		}
		// Later, a failed read and a corrupt marker: on is kept, never left
		// and re-entered (its time stands).
		l.clock.Advance(10 * time.Minute)
		fault := &markerFaultStore{Store: l.fx.rel}
		fault.fail.Store(true)
		l.fx.srv.cfg.Releases = fault
		l.fx.srv.lifetimesWatchOnce(context.Background())
		l.fx.srv.cfg.Releases = l.fx.rel
		if _, err := l.fx.rel.Put(context.Background(), lifetimesCutoverKey, []byte("corrupt"), markerETag(t, l.fx.rel, lifetimesCutoverKey)); err != nil {
			t.Fatal(err)
		}
		l.fx.srv.lifetimesWatchOnce(context.Background())
		if after := l.fx.srv.cutover.status(); after.State != "on" || !after.At.Equal(st.At) {
			t.Fatalf("after a failed read and a corrupt marker = %+v, want on since %v (latched)", after, st.At)
		}
	})

	t.Run("a restart into an existing marker settles from its own start", func(t *testing.T) {
		for name, age := range map[string]time.Duration{"older than the settle": 10 * time.Minute, "10 s old": 10 * time.Second} {
			t.Run(name, func(t *testing.T) {
				l := newLifetimesFx(t)
				body, _ := json.Marshal(cutoverMarker{At: l.clock.Now().Add(-age), By: "paul@keymail.dev"})
				if _, err := l.fx.rel.Put(context.Background(), lifetimesCutoverKey, body, ""); err != nil {
					t.Fatal(err)
				}
				start := l.clock.Now()
				srv, err := NewServer(l.fx.srv.cfg, l.fx.st)
				if err != nil {
					t.Fatal(err)
				}
				if st := srv.cutover.status(); st.State != "draining" || st.Pending != 0 {
					t.Fatalf("a restart into a marker = %+v, want draining with nothing pending", st)
				}
				l.clock.Advance(lifetimeSettle - time.Second)
				srv.lifetimesWatchOnce(context.Background())
				if got := srv.cutover.status().State; got != "draining" {
					t.Fatalf("59 s after the start = %s, want draining", got)
				}
				l.clock.Advance(time.Second)
				srv.lifetimesWatchOnce(context.Background())
				if st := srv.cutover.status(); st.State != "on" || !st.At.Equal(start.Add(lifetimeSettle)) {
					t.Fatalf("60 s after the start = %+v, want on", st)
				}
			})
		}
	})
}

func markerETag(t *testing.T, st release.Store, key string) string {
	t.Helper()
	_, etag, err := st.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return etag
}

func TestActivationRequiresAValidatedMarker(t *testing.T) {
	clock := &lifetimesClock{t: time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)}
	g := newCutoverGate(clock.Now)
	g.observe(nil, nil, clock.Now())
	g.observe(nil, errors.New("timeout"), clock.Now())
	if g.current() != cutoverDraining {
		t.Fatalf("a read failure from before = %s, want draining", g.current())
	}
	clock.Advance(2 * lifetimeSettle)
	if g.activateWhenDrained(clock.Now()) || g.current() != cutoverDraining {
		t.Fatalf("no units, 120 s, no validated marker = %s, want draining, not on", g.current())
	}
	if _, ok, why := g.admit(clock.Now(), true); ok || why != msgLifetimesDraining {
		t.Fatalf("a mutation while draining by uncertainty = %v %q", ok, why)
	}
	g.observe(nil, nil, clock.Now())
	if g.current() != cutoverBefore {
		t.Fatalf("a successful absent read = %s, want before", g.current())
	}
	at := clock.Now()
	g.observe(&cutoverMarker{At: at, By: "paul@keymail.dev"}, nil, at)
	if g.current() != cutoverDraining {
		t.Fatalf("a present read = %s, want draining", g.current())
	}
	clock.Advance(lifetimeSettle - time.Second)
	if g.activateWhenDrained(clock.Now()) {
		t.Fatal("on before the settle")
	}
	clock.Advance(time.Second)
	if !g.activateWhenDrained(clock.Now()) {
		t.Fatalf("not on after the settle: %s", g.current())
	}

	// A restart into a 10-minute-old marker: draining, then on 60 s after
	// the process's start, not at once.
	r := newCutoverGate(clock.Now)
	start := clock.Now()
	r.observe(&cutoverMarker{At: start.Add(-10 * time.Minute)}, nil, start)
	if r.current() != cutoverDraining || r.activateWhenDrained(start) {
		t.Fatalf("a restart into an old marker = %s, want draining", r.current())
	}
	if r.activateWhenDrained(start.Add(lifetimeSettle - time.Nanosecond)) {
		t.Fatal("on before 60 s after the start")
	}
	if !r.activateWhenDrained(start.Add(lifetimeSettle)) {
		t.Fatal("not on 60 s after the start")
	}
}

// ---- admission ------------------------------------------------------------

func TestDrainingRefusesEveryClaimsOffMutation(t *testing.T) {
	l := newLifetimesFx(t)
	legacyRecord(t, l.fx.rel, ltOne, "edge")
	legacyRecord(t, l.fx.rel, ltOld, "edge")
	retiredSlot(t, l.fx.rel, ltOld)
	base := instancesURL(l.fx, "bab", ltApp)
	// Before the cutover a read is legacy: the obsolete body still shows.
	if code, _, body := rawReq(t, http.MethodGet, base+"/"+ltOld, l.member, ""); code != http.StatusOK {
		t.Fatalf("before, the legacy read = %d %s, want 200", code, body)
	}
	if code, _, body := l.cutover(t, l.operator); code != http.StatusOK {
		t.Fatalf("cutover = %d %s", code, body)
	}
	before := cutoverBucket(t, l.fx.rel)
	for _, c := range []struct{ name, method, url, body string }{
		{"create", http.MethodPost, base, `{"host":"new.shop.example.com"}`},
		{"update", http.MethodPatch, base + "/" + ltOne, `{"upstreams":[]}`},
		{"delete", http.MethodDelete, base + "/" + ltOne, ""},
		{"channel", http.MethodPost, base + "/" + ltOne + "/channel", `{"channel":"beta"}`},
		{"updates", http.MethodPut, base + "/" + ltOne + "/updates", `{"auto":true}`},
		{"import upload", http.MethodPut, base + "/" + ltOne + "/import?seed=x", "x"},
		{"run", http.MethodPost, base + "/" + ltOne + "/runs", `{}`},
		{"trash the app", http.MethodPost, l.fx.ts.URL + "/api/cli/apps/bab/shop/delete", `{}`},
		{"browser restart", http.MethodPost, l.fx.u("/apps/shop/instances/" + ltOne + "/restart"), ""},
		{"browser detach", http.MethodPost, l.fx.u("/apps/shop/domains/detach"), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, _, body := rawReq(t, c.method, c.url, l.member, c.body)
			msg := cutoverErrorOf(body)
			if !strings.Contains(c.url, "/api/") {
				msg = strings.TrimSpace(body)
			}
			if code != http.StatusServiceUnavailable || msg != msgLifetimesDraining {
				t.Fatalf("= %d %s, want 503 draining", code, body)
			}
		})
	}
	if after := cutoverBucket(t, l.fx.rel); len(after) != len(before) {
		t.Fatalf("the refused doors changed the bucket: %d keys, then %d", len(before), len(after))
	} else {
		for k, e := range before {
			if after[k] != e {
				t.Fatalf("the refused doors rewrote %s", k)
			}
		}
	}
	// GETs answer, judged: the obsolete body is absent, the valid one reads.
	if code, _, body := rawReq(t, http.MethodGet, base+"/"+ltOne, l.member, ""); code != http.StatusOK {
		t.Fatalf("GET one = %d %s", code, body)
	}
	if code, _, body := rawReq(t, http.MethodGet, base+"/"+ltOld, l.member, ""); code != http.StatusNotFound {
		t.Fatalf("GET of the obsolete body while draining = %d %s, want 404 (judged)", code, body)
	}
	requireListing(t, l, ltOne)
}

func requireListing(t *testing.T, l lifetimesFx, hosts ...string) {
	t.Helper()
	code, _, body := rawReq(t, http.MethodGet, instancesURL(l.fx, "bab", ltApp), l.member, "")
	if code != http.StatusOK {
		t.Fatalf("list = %d %s", code, body)
	}
	var list struct {
		Instances []provision.Record `json:"instances"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range list.Instances {
		got = append(got, r.Host)
	}
	if strings.Join(got, ",") != strings.Join(hosts, ",") {
		t.Fatalf("list = %v, want %v", got, hosts)
	}
}

func TestActivationWaitsForAdmittedWork(t *testing.T) {
	t.Run("the channel door and the import continuation", testActivationWaitsForChannelAndImport)
	t.Run("the create door", testActivationWaitsForTheCreateDoor) // lifetimes_create_test.go
}

func testActivationWaitsForChannelAndImport(t *testing.T) {
	clock := useLifetimesClock(t)
	f := newImportFixture(t)
	if err := f.fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	l := lifetimesFx{fx: f.fx, clock: clock, member: f.token, operator: cliToken(t, f.fx, "paul@keymail.dev", "code-lifetimes-op")}
	const chanHost = "chan.shop.example.com"
	legacyRecord(t, f.fx.rel, chanHost, "edge")
	body, _ := sqliteBytes(t)
	begun := f.begun(t, importHost, body)

	// Two units admitted before the marker: the channel door, held before
	// its record write, and the import's detached continuation, held in its
	// check.
	pauses := map[string]*putPause{provision.RecordKey("bab", fromApp, chanHost): {nth: 1}}
	pausePuts(t, f.fx, pauses)
	checking, proceed := make(chan struct{}), make(chan struct{})
	letCheckRun := sync.OnceFunc(func() { close(proceed) })
	old := checkSeedDBConsole
	t.Cleanup(func() { checkSeedDBConsole = old })
	t.Cleanup(letCheckRun) // a failed assertion must not strand the continuation
	var once sync.Once
	checkSeedDBConsole = func(ctx context.Context, path string) error {
		once.Do(func() { close(checking) })
		<-proceed
		return old(ctx, path)
	}
	moved := make(chan int, 1)
	go func() {
		code, _, _ := rawReq(t, http.MethodPost, channelURL(f.fx, "bab", fromApp, chanHost), f.token, `{"channel":"beta"}`)
		moved <- code
	}()
	waitForSignal(t, pauses[provision.RecordKey("bab", fromApp, chanHost)].entered, "the channel door's record write")
	if code, out := uploadImport(t, f, importHost, body); code != http.StatusAccepted {
		t.Fatalf("upload = %d %v", code, out)
	}
	waitForSignal(t, checking, "the import's check")

	at := clock.Now()
	code, st, out := l.cutover(t, l.operator)
	if code != http.StatusOK || st.State != "draining" || st.Pending != 2 {
		t.Fatalf("cutover = %d %s, want draining with 2 pending", code, out)
	}
	clock.Advance(time.Second)
	if code, _, out := rawReq(t, http.MethodPost, f.url, f.token, `{"host":"late.shop.example.com"}`); code != http.StatusServiceUnavailable || cutoverErrorOf(out) != msgLifetimesDraining {
		t.Fatalf("a create at At + 1 s = %d %s, want 503 draining", code, out)
	}
	clock.Advance(lifetimeSettle)
	f.fx.srv.lifetimesWatchOnce(context.Background())
	if st := f.fx.srv.cutover.status(); st.State != "draining" || st.Pending != 2 || !st.At.Equal(at) {
		t.Fatalf("61 s after the marker with both running = %+v, want draining, 2 pending", st)
	}

	close(pauses[provision.RecordKey("bab", fromApp, chanHost)].release)
	if code := <-moved; code != http.StatusOK {
		t.Fatalf("the channel move = %d, want 200", code)
	}
	if got := recordChannel(t, f.fx, fromApp, chanHost); got != "beta" {
		t.Fatalf("channel = %q, want the legacy write to land", got)
	}
	if raw := rawRecord(t, f.fx.rel, chanHost); bytes.Contains(raw, []byte("record_seq")) {
		t.Fatalf("the channel write carries a record sequence; a before unit writes legacy: %s", raw)
	}
	if st := f.fx.srv.cutover.status(); st.Pending != 1 {
		t.Fatalf("after the channel door = %+v, want 1 pending", st)
	}

	letCheckRun()
	f.fx.srv.seedCopies.Wait()
	rec, err := f.record(t, importHost)
	if err != nil {
		t.Fatal(err)
	}
	requireImportState(t, rec, begun.Seed.ID, seeds.StateUploaded, "")
	if raw := rawRecord(t, f.fx.rel, importHost); bytes.Contains(raw, []byte("record_seq")) {
		t.Fatalf("the import's write carries a record sequence: %s", raw)
	}
	last := clock.Now()
	if st := f.fx.srv.cutover.status(); st.Pending != 0 || st.State != "draining" {
		t.Fatalf("both finished = %+v, want draining with none pending", st)
	}
	clock.Advance(lifetimeSettle - time.Second)
	f.fx.srv.lifetimesWatchOnce(context.Background())
	if f.fx.srv.lifetimesOn() {
		t.Fatal("on before the settle after the last legacy unit")
	}
	clock.Advance(time.Second)
	f.fx.srv.lifetimesWatchOnce(context.Background())
	if st := f.fx.srv.cutover.status(); st.State != "on" || !st.At.Equal(last.Add(lifetimeSettle)) {
		t.Fatalf("60 s after the last legacy unit = %+v, want on", st)
	}
}

func TestNoUnitChangesModeMidFlight(t *testing.T) {
	l := newLifetimesFx(t)
	s := l.fx.srv
	ctx := context.Background()
	early, ok, _ := s.lifetimesAdmit(ctx, true)
	if !ok || early.mode != cutoverBefore {
		t.Fatalf("admitted before the marker: %+v %v", early, ok)
	}
	earlyCtx := s.recordCtx(ctx, early)
	if code, _, body := l.cutover(t, l.operator); code != http.StatusOK {
		t.Fatalf("cutover = %d %s", code, body)
	}
	read, ok, _ := s.lifetimesAdmit(ctx, false)
	if !ok || provision.JudgeFrom(s.recordCtx(ctx, read)) == nil {
		t.Fatal("a read admitted while draining is not judged")
	}
	read.done()
	l.clock.Advance(10 * time.Minute)
	s.lifetimesWatchOnce(ctx)
	if s.lifetimesOn() {
		t.Fatal("on while a unit admitted before the marker runs")
	}
	if provision.JudgeFrom(earlyCtx) != nil || provision.JudgeFrom(s.recordCtx(ctx, early)) != nil {
		t.Fatal("the unit admitted before the marker gained a judge")
	}
	early.done()
	early.done() // exactly one end, however often called
	if st := s.cutover.status(); st.Pending != 0 {
		t.Fatalf("pending = %d after one unit ended twice", st.Pending)
	}
	l.clock.Advance(lifetimeSettle)
	s.lifetimesWatchOnce(ctx)
	late, ok, _ := s.lifetimesAdmit(ctx, true)
	if !ok || late.mode != cutoverOn || provision.JudgeFrom(s.recordCtx(ctx, late)) == nil {
		t.Fatalf("a unit admitted on = %+v %v, want the judge", late, ok)
	}
	late.done()
	if provision.JudgeFrom(s.recordCtx(ctx, early)) != nil {
		t.Fatal("the before unit's context changed mode after activation")
	}
}

func TestWorkersLoopAcrossTheCutover(t *testing.T) {
	l := newLifetimesFx(t)
	s := l.fx.srv
	ctx, cancel := context.WithCancel(context.Background())

	type seen struct {
		judged bool
		mode   cutoverState
	}
	var mu sync.Mutex
	var sweeps []seen
	sweepHeld, sweepGo := make(chan struct{}), make(chan struct{})
	lifetimesIterationHook = func(name string, ictx context.Context, u *admittedUnit) {
		if name != "seeds pass" {
			return
		}
		mu.Lock()
		sweeps = append(sweeps, seen{provision.JudgeFrom(ictx) != nil, u.mode})
		first := len(sweeps) == 1
		mu.Unlock()
		if first {
			close(sweepHeld)
			<-sweepGo
		}
	}

	// The recovery and migration passes of Tasks 3 and 5 run only on: two
	// stand-in passes, started before the marker on the real loop.
	var iterations atomic.Int32
	ran := make(chan bool, 64)
	var wg sync.WaitGroup
	for _, name := range []string{"recovery pass", "migration pass"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lifetimesWorker(ctx, time.Millisecond, func(ctx context.Context) {
				iterations.Add(1)
				s.lifetimesIteration(ctx, name, true, true, func(ctx context.Context) { ran <- provision.JudgeFrom(ctx) != nil })
			})
		}()
	}
	t.Cleanup(func() {
		cancel()
		wg.Wait()
		lifetimesIterationHook = nil
	})

	sweepDone := make(chan struct{})
	go func() { s.seedsIteration(ctx); close(sweepDone) }()
	waitForSignal(t, sweepHeld, "the first seed sweep iteration")
	if code, st, body := l.cutover(t, l.operator); code != http.StatusOK || st.Pending < 1 {
		t.Fatalf("cutover = %d %s, want draining with the sweep pending", code, body)
	}
	for spun := time.Now(); iterations.Load() < 20; time.Sleep(time.Millisecond) {
		if time.Since(spun) > 10*time.Second {
			t.Fatalf("the stand-in passes iterated %d times in 10 s, want 20", iterations.Load())
		}
	}
	select {
	case <-ran:
		t.Fatal("a pass that needs on ran before activation")
	default:
	}
	close(sweepGo)
	waitForSignal(t, sweepDone, "the first sweep to finish")
	l.clock.Advance(lifetimeSettle)
	s.lifetimesWatchOnce(context.Background())
	if !s.lifetimesOn() {
		t.Fatalf("not on: %+v", s.cutover.status())
	}
	for i := 0; i < 2; i++ {
		select {
		case judged := <-ran:
			if !judged {
				t.Fatal("a pass ran on without the judge")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the passes did not run after activation without a restart")
		}
	}
	s.seedsIteration(ctx)
	mu.Lock()
	defer mu.Unlock()
	if len(sweeps) != 2 || sweeps[0].judged || sweeps[0].mode != cutoverBefore || !sweeps[1].judged || sweeps[1].mode != cutoverOn {
		t.Fatalf("seed sweeps = %+v, want a legacy one then a judged one", sweeps)
	}
}

func TestMarkerFailureAfterActivationKeepsJudgedReads(t *testing.T) {
	l := newLifetimesFx(t)
	legacyRecord(t, l.fx.rel, ltOne, "edge")
	legacyRecord(t, l.fx.rel, ltOld, "edge")
	retiredSlot(t, l.fx.rel, ltOld)
	if code, _, body := l.cutover(t, l.operator); code != http.StatusOK {
		t.Fatalf("cutover = %d %s", code, body)
	}
	l.clock.Advance(lifetimeSettle)
	l.fx.srv.lifetimesWatchOnce(context.Background())
	if !l.fx.srv.lifetimesOn() {
		t.Fatal("not on")
	}
	fault := &markerFaultStore{Store: l.fx.rel}
	fault.fail.Store(true)
	l.fx.srv.cfg.Releases = fault
	l.fx.srv.lifetimesWatchOnce(context.Background())
	if !l.fx.srv.lifetimesOn() {
		t.Fatal("a failed marker read left on")
	}
	base := instancesURL(l.fx, "bab", ltApp)
	if code, _, body := rawReq(t, http.MethodGet, base+"/"+ltOld, l.member, ""); code != http.StatusNotFound {
		t.Fatalf("GET of the obsolete body = %d %s, want 404", code, body)
	}
	if code, _, body := rawReq(t, http.MethodGet, base+"/"+ltOne, l.member, ""); code != http.StatusOK {
		t.Fatalf("GET one = %d %s", code, body)
	}
	requireListing(t, l, ltOne)
}

// lateDeleteStore answers a Delete with a timeout and applies it 5 s later
// on the clock: a request storage had fully received when the client gave
// up.
type lateDeleteStore struct {
	release.Store
	clock   *lifetimesClock
	mu      sync.Mutex
	pending map[string]time.Time
	landed  map[string]time.Time
}

func (d *lateDeleteStore) Delete(_ context.Context, key string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pending[key] = d.clock.Now().Add(5 * time.Second)
	return context.DeadlineExceeded
}

func (d *lateDeleteStore) apply(t *testing.T) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.clock.Now()
	for key, at := range d.pending {
		if now.Before(at) {
			continue
		}
		if err := d.Store.Delete(context.Background(), key); err != nil {
			t.Fatal(err)
		}
		d.landed[key] = now
		delete(d.pending, key)
	}
}

func TestSettleStartsAfterTheLastLegacyUnit(t *testing.T) {
	l := newLifetimesFx(t)
	s := l.fx.srv
	legacyRecord(t, l.fx.rel, ltOne, "edge")
	late := &lateDeleteStore{Store: l.fx.rel, clock: l.clock, pending: map[string]time.Time{}, landed: map[string]time.Time{}}
	s.cfg.Releases = late
	u, ok, _ := s.lifetimesAdmit(context.Background(), true)
	if !ok || u.mode != cutoverBefore {
		t.Fatal("the legacy unit was not admitted")
	}
	if code, _, body := l.cutover(t, l.operator); code != http.StatusOK {
		t.Fatalf("cutover = %d %s", code, body)
	}
	l.clock.Advance(10 * time.Minute)
	key := provision.RecordKey(release.OpsAccount, ltApp, ltOne)
	if err := late.Delete(context.Background(), key); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the ambiguous delete = %v", err)
	}
	ended := l.clock.Now()
	u.done()
	var on time.Time
	for i := 0; i <= 61 && on.IsZero(); i++ {
		late.apply(t)
		s.lifetimesWatchOnce(context.Background())
		if s.lifetimesOn() {
			on = l.clock.Now()
			break
		}
		l.clock.Advance(time.Second)
	}
	if on.IsZero() || on.Before(ended.Add(lifetimeSettle)) {
		t.Fatalf("on at %v, want no earlier than %v (the marker is 10 min old)", on, ended.Add(lifetimeSettle))
	}
	landed, ok := late.landed[key]
	if !ok || !landed.Before(on) || len(late.pending) != 0 {
		t.Fatalf("the late delete landed %v (pending %v), want before activation at %v", landed, late.pending, on)
	}
	if _, _, err := l.fx.rel.Get(context.Background(), key); err == nil {
		t.Fatal("the record is still there")
	}
}

func TestDetachedContinuationsOwnTheirUnit(t *testing.T) {
	t.Run("import upload", func(t *testing.T) {
		useLifetimesClock(t)
		f := newImportFixture(t)
		body, _ := sqliteBytes(t)
		begun := f.begun(t, importHost, body)
		key := provision.RecordKey("bab", fromApp, importHost)
		pauses := map[string]*putPause{key: {nth: 1}}
		pausePuts(t, f.fx, pauses)
		if code, out := uploadImport(t, f, importHost, body); code != http.StatusAccepted {
			t.Fatalf("upload = %d %v", code, out)
		}
		waitForSignal(t, pauses[key].entered, "the continuation's record write")
		if st := f.fx.srv.cutover.status(); st.Pending != 1 {
			t.Fatalf("the handler answered; the continuation still writes: pending = %d, want 1", st.Pending)
		}
		close(pauses[key].release)
		f.fx.srv.seedCopies.Wait()
		if st := f.fx.srv.cutover.status(); st.Pending != 0 {
			t.Fatalf("after the job's last write pending = %d, want 0 (exactly one end)", st.Pending)
		}
		rec, err := f.record(t, importHost)
		if err != nil {
			t.Fatal(err)
		}
		requireImportState(t, rec, begun.Seed.ID, seeds.StateUploaded, "")
	})
	t.Run("copy from", func(t *testing.T) {
		useLifetimesClock(t)
		f := newFromFixture(t, 2)
		key := provision.RecordKey("bab", fromApp, fromHost)
		pauses := map[string]*putPause{key: {nth: 2}} // the reservation, then the job's
		pausePuts(t, f.fx, pauses)
		code, out := f.create(t, fromBody)
		if code != http.StatusAccepted {
			t.Fatalf("copy = %d %v", code, out)
		}
		waitForSignal(t, pauses[key].entered, "the copy's record write")
		if st := f.fx.srv.cutover.status(); st.Pending != 1 {
			t.Fatalf("the handler answered; the copy still writes: pending = %d, want 1", st.Pending)
		}
		close(pauses[key].release)
		f.fx.srv.seedCopies.Wait()
		if st := f.fx.srv.cutover.status(); st.Pending != 0 {
			t.Fatalf("after the copy's last write pending = %d, want 0", st.Pending)
		}
		if rec, err := f.record(t, fromHost); err != nil || rec.Seed == nil {
			t.Fatalf("record = %+v %v", rec, err)
		}
	})
}
