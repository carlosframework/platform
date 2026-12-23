package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appicon"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// A look goes only to an address that answers for the live version now.
func TestIconSiteOf(t *testing.T) {
	// What sleeps when idle may have done so since it was last seen awake.
	sleepy := func(host, version string) RouteView {
		r := up(host, version)
		r.Hibernate = true
		return r
	}
	named := up("a", "v2")
	named.PublicHost = "shop.example"
	gated := up("a", "v2")
	gated.Gated = true
	worker := up("a", "v2")
	worker.Kind = "sidecar"
	other := up("a", "v2")
	other.Account = "zed"
	static := RouteView{Host: "s", Kind: "static"}
	justOut := stateApp(static)
	held := stateApp(up("a", "v2"))
	for i := range justOut.Channels {
		justOut.Channels[i].PromotedAt = stateNow.Add(-time.Minute)
		held.Channels[i].BakedUntil = stateNow.Add(time.Hour)
	}
	unlisted := stateApp(up("a", "v2"))
	unlisted.partial = true
	seen := func(ago time.Duration) []InstanceMetrics {
		return []InstanceMetrics{{Host: "a", Box: "box-1", ObservedAt: stateNow.Add(-ago)}}
	}
	remote := func(ago time.Duration) RouteView {
		r := sleepy("a", "v2")
		r.remote, r.box, r.boxAwake, r.boxAt = true, "box-2", true, stateNow.Add(-ago)
		return r
	}
	none := iconSite{}
	at := func(host string, until time.Duration) iconSite { return iconSite{host, "v2", stateNow.Add(until)} }
	for name, tc := range map[string]struct {
		view    *AppView
		metrics []InstanceMetrics
		want    iconSite
	}{
		"awake on the live version":     {stateApp(up("a", "v2")), reporting("a"), at("a", 2*time.Minute)},
		"by the name it is shown by":    {stateApp(named), reporting("a"), at("shop.example", 2*time.Minute)},
		"asleep":                        {stateApp(sleepy("a", "v2")), reporting(), none},
		"the awake one of two":          {stateApp(sleepy("a", "v2"), up("b", "v2")), reporting("b"), at("b", 2*time.Minute)},
		"awake a minute ago":            {stateApp(sleepy("a", "v2")), seen(time.Minute), at("a", time.Minute)},
		"awake three minutes ago":       {stateApp(sleepy("a", "v2")), seen(3 * time.Minute), none},
		"always on, by an old reading":  {stateApp(up("a", "v2")), seen(3 * time.Minute), at("a", 2*time.Minute)},
		"its box said awake just now":   {stateApp(remote(0)), nil, at("a", 2*time.Minute)},
		"its box said awake long ago":   {stateApp(remote(3 * time.Minute)), nil, none},
		"still on the version before":   {stateApp(up("a", "v1")), reporting("a"), none},
		"part way":                      {stateApp(up("a", "v1"), up("b", "v2")), reporting("a", "b"), none},
		"not reporting":                 {stateApp(up("a", "v2")), reporting(), none},
		"copies that may be missing":    {unlisted, reporting("a"), none},
		"waiting out its safety delay":  {held, reporting("a"), none},
		"behind a password or sign-in":  {stateApp(gated), reporting("a"), none},
		"only a worker":                 {stateApp(worker), reporting("a"), none},
		"another account's of the name": {stateApp(other), reporting("a"), none},
		"static":                        {stateApp(static), nil, at("s", 2*time.Minute)},
		"static, released just now":     {justOut, nil, none},
		"nothing deployed":              {&AppView{App: "kass"}, nil, none},
	} {
		r := readings(tc.metrics, nil)
		if got := iconSiteOf(tc.view, "bab", tallyCopies(tc.view, "bab", r), r, stateNow); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

// iconWeb is the sites of a test's apps: address to picture, nil for none.
// at runs when an address is first asked.
type iconWeb struct {
	pics  map[string][]byte
	at    map[string]func(context.Context)
	asked []string
}

func (w *iconWeb) RoundTrip(r *http.Request) (*http.Response, error) {
	w.asked = append(w.asked, r.URL.String())
	if f := w.at[r.URL.Host]; f != nil {
		delete(w.at, r.URL.Host)
		f(r.Context())
	}
	res := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: r, Body: http.NoBody}
	if r.URL.Path != "/" {
		pic := w.pics[r.URL.Host]
		if pic == nil {
			res.StatusCode = http.StatusNotFound
		}
		res.Body = io.NopCloser(bytes.NewReader(pic))
	}
	return res, nil
}

func TestFindIcon(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx, now := context.Background(), time.Now()
	freshApp(t, fx, "blog")
	life := lifetimeOf(t, fx, "blog")
	web := &iconWeb{pics: map[string][]byte{}}
	fx.srv.iconHTTP = &http.Client{Transport: web}
	look := func(version string, at time.Time) (asked int) {
		t.Helper()
		before := len(web.asked)
		if err := fx.srv.findIcon(ctx, iconLook{OpsAccountID, "blog", life, iconSite{"blog.example", version, time.Now().Add(time.Minute)}}, at); err != nil {
			t.Fatal(err)
		}
		return len(web.asked) - before
	}
	// A failure is tried again after 10 minutes and after an hour, then left
	// until the next version.
	for _, step := range []struct {
		after time.Duration
		asks  bool
	}{{0, true}, {time.Minute, false}, {11 * time.Minute, true}, {30 * time.Minute, false}, {72 * time.Minute, true}, {24 * time.Hour, false}} {
		if asked := look("v1", now.Add(step.after)); (asked > 0) != step.asks {
			t.Errorf("after %v: %d requests, want any %v", step.after, asked, step.asks)
		}
	}
	web.pics["blog.example"] = iconFile(t, 120, iconRed)
	now = now.Add(48 * time.Hour)
	if look("v2", now) == 0 || iconOf(t, fx, "blog").Source != iconFound {
		t.Fatalf("a new version's icon was not found: %+v", iconOf(t, fx, "blog"))
	}
	if look("v2", now.Add(24*time.Hour)) != 0 {
		t.Error("a version was looked at again after its icon was found")
	}
	// The last one found stays when the next version has none, and so does
	// where it came from.
	hash := iconOf(t, fx, "blog").Hash
	web.pics["blog.example"] = nil
	if look("v3", now) == 0 || iconOf(t, fx, "blog").Hash != hash {
		t.Error("the last icon found did not stay")
	}
	var from, version string
	if err := fx.st.db.QueryRow(`SELECT found_at, found_version FROM app_icon_looks WHERE lifetime = ?`, life).Scan(&from, &version); err != nil ||
		from != "https://blog.example/favicon.ico" || version != "v2" {
		t.Errorf("the icon is said to be from %q at %q (%v)", from, version, err)
	}
	if look("v2", now.Add(time.Hour)) != 0 {
		t.Error("rolled back to the version its icon is from, it was looked at again")
	}
	// No request goes out once the app may have gone to sleep: not the
	// first, and not the next of a look that is under way.
	for name, tc := range map[string]struct {
		left time.Duration
		want int
	}{"before the first": {-time.Second, 0}, "after the first": {200 * time.Millisecond, 1}} {
		web.asked = nil
		web.at = map[string]func(context.Context){"blog.example": func(ctx context.Context) { <-ctx.Done() }}
		l := iconLook{OpsAccountID, "blog", life, iconSite{"blog.example", name, time.Now().Add(tc.left)}}
		if err := fx.srv.findIcon(ctx, l, now); err != nil || len(web.asked) != tc.want {
			t.Errorf("time ran out %s request: asked %q (%v)", name, web.asked, err)
		}
		// A look that asked nothing is not one of the version's three.
		if counted := iconOf(t, fx, "blog").looked.version == name; counted != (tc.want > 0) {
			t.Errorf("time ran out %s request: counted %v", name, counted)
		}
	}
	web.at = nil
	// One set by hand ends the looking.
	if err := fx.st.SetAppIcon(ctx, OpsAccountID, life, iconSet, iconFile(t, 8, iconBlue), now); err != nil {
		t.Fatal(err)
	}
	if look("v4", now) != 0 {
		t.Error("looked for an icon that is set by hand")
	}
	for name, stmt := range map[string]string{
		"a demo": `UPDATE apps SET demo_id = 'd1' WHERE app = 'demo'`, "a trashed app": `UPDATE apps SET deleted_at = 1 WHERE app = 'demo'`,
		"another account's": `UPDATE apps SET account_id = 4244 WHERE app = 'demo'`,
		// Its old name may be another app's by now, and the site too.
		"a renamed app": `UPDATE apps SET app = 'demo-two' WHERE app = 'demo'`,
	} {
		freshApp(t, fx, "demo")
		id := lifetimeOf(t, fx, "demo")
		if _, err := fx.st.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
		if owed, err := fx.st.startIconLook(ctx, iconLook{OpsAccountID, "demo", id, iconSite{version: "v1"}}, now); owed || err != nil {
			t.Errorf("%s is owed a look (%v)", name, err)
		}
		if _, err := fx.st.db.Exec(`DELETE FROM apps WHERE app LIKE 'demo%'`); err != nil {
			t.Fatal(err)
		}
	}
	// And it goes with the app.
	if err := errors.Join(fx.st.TrashAppRow(OpsAccountID, "blog", now), fx.st.PurgeAppRow(OpsAccountID, "blog")); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := fx.st.db.QueryRow(`SELECT COUNT(*) FROM app_icon_looks`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d looks outlived their app (%v)", n, err)
	}
}

// redirectsFrom answers for a public host with a redirect to a private one,
// and leaves the rest to the real transport.
type redirectsFrom struct {
	host, to string
	real     http.RoundTripper
}

func (f redirectsFrom) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != f.host {
		return f.real.RoundTrip(r)
	}
	return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {f.to}}, Body: http.NoBody, Request: r}, nil
}

// The real client never reaches a private address, first or by redirect.
func TestIconLookStaysPublic(t *testing.T) {
	reached := false
	private := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer private.Close()
	c := newIconHTTPClient()
	res, err := c.Get(private.URL)
	if err == nil {
		res.Body.Close()
	}
	if !errors.Is(err, errRefusedAddr) || reached {
		t.Errorf("a private address: %v, reached %v", err, reached)
	}
	c.Transport = redirectsFrom{"shop.example", "https://127.0.0.1/", c.Transport}
	keep := func(_ context.Context, b []byte) ([]byte, error) { return b, nil }
	if _, _, err := appicon.Find(context.Background(), c, "shop.example", keep); !errors.Is(err, errRefusedAddr) {
		t.Errorf("a redirect to a private address: %v", err)
	}
}

// countingReads counts what is read from storage.
type countingReads struct {
	release.Store
	n atomic.Int64
}

func (c *countingReads) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.n.Add(1)
	return c.Store.Get(ctx, key)
}

func (c *countingReads) List(ctx context.Context, prefix string) ([]string, error) {
	c.n.Add(1)
	return c.Store.List(ctx, prefix)
}

// The app list, the Overview and Check again ask for a look at an awake app
// that is owed one, and the pages neither wait for it nor read storage for it.
func TestPagesQueueIconLooks(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	srv, st := tb.fx.srv, tb.fx.st
	web := &iconWeb{}
	srv.iconHTTP = &http.Client{Transport: web}
	store := &countingReads{Store: srv.cfg.Releases}
	srv.cfg.Releases = store
	acct := tb.account(t)
	life, _, err := st.AppLifetime(context.Background(), acct.ID, "shop")
	if err != nil {
		t.Fatal(err)
	}
	queued := func() (n int) {
		t.Helper()
		for {
			select {
			case l := <-srv.iconLooks:
				if n++; l.acct != acct.ID || l.app != "shop" || l.lifetime != life || l.site.host != remoteHost || l.site.version != "v3" {
					t.Errorf("queued %+v", l)
				}
			default:
				return n
			}
		}
	}
	// view is how many looks a page asks for, and its storage reads.
	view := func(path string) (looks, reads int) {
		t.Helper()
		before := store.n.Load()
		tb.page(t, path)
		return queued(), int(store.n.Load() - before)
	}
	pages := []string{"/", "/apps/shop"}
	owed := map[string]int{}
	for _, path := range pages {
		view(path) // fills the caches
		looks, reads := view(path)
		if looks != 1 {
			t.Errorf("%s asked for %d looks", path, looks)
		}
		owed[path] = reads
	}
	look := iconLook{acct.ID, "shop", life, iconSite{remoteHost, "v3", time.Now().Add(time.Minute)}}
	if ok, err := st.startIconLook(context.Background(), look, time.Now()); !ok || err != nil {
		t.Fatal(ok, err)
	}
	for _, path := range pages {
		if looks, reads := view(path); looks != 0 || reads != owed[path] {
			t.Errorf("just looked at, %s asked for %d looks and read storage %d times, %d when one was owed", path, looks, reads, owed[path])
		}
	}
	res, err := tb.browser.PostForm(tb.fx.ts.URL+"/a/"+tb.sqid+"/apps/shop/icon", url.Values{"csrf": {sessionToken(t, tb.fx, tb.browser)}, "refresh": {"1"}})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if n := queued(); n != 1 {
		t.Errorf("Check again queued %d looks", n)
	}
	if err := st.SetAppIcon(context.Background(), acct.ID, life, iconSet, iconFile(t, 8, iconRed), time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, path := range pages {
		if looks, _ := view(path); looks != 0 {
			t.Errorf("set by hand, %s asked for %d looks", path, looks)
		}
	}
	if len(web.asked) != 0 {
		t.Errorf("a page asked the app itself: %q", web.asked)
	}
	// A full queue drops the ask.
	for range iconLooksQueued + 5 {
		srv.queueIconLook(acct, "shop", AppIcon{Lifetime: life}, look.site)
	}
	if n := queued(); n != iconLooksQueued {
		t.Errorf("%d queued", n)
	}
}

func TestLookAgain(t *testing.T) {
	fx := newConsoleFixture(t)
	c, csrf := signInAs(t, fx, "paul@keymail.dev", "code-icon-again")
	ctx, life := context.Background(), lifetimeOf(t, fx, "kass")
	look := iconLook{OpsAccountID, "kass", life, iconSite{host: "kass.example", version: "v2"}}
	if _, err := fx.st.startIconLook(ctx, look, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, _, page := get(t, c, fx.u("/apps/kass/settings"))
	pageHas(t, "settings", page, esc(say("icon.auto")), say("icon.refresh"), `name="refresh"`)
	res, err := c.PostForm(fx.u("/apps/kass/icon"), url.Values{"csrf": {csrf}, "refresh": {"1"}})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	_, _, page = get(t, c, fx.u("/apps/kass/settings"))
	pageHas(t, "after Check again", page, esc(say("icon.looking", "app", "kass")))
	if i := iconOf(t, fx, "kass"); !i.looked.owes("v2", time.Now()) {
		t.Errorf("the look was not owed again: %+v", i)
	}
	if err := fx.st.foundIcon(ctx, look, iconFile(t, 8, iconRed), "https://kass.example/i.png", time.Now().Add(-3*time.Hour-time.Minute)); err != nil {
		t.Fatal(err)
	}
	// That look was under way when Check again was pressed: its icon keeps its
	// own address and version, and the new look is still owed.
	var from, version string
	if err := fx.st.db.QueryRow(`SELECT found_at, found_version FROM app_icon_looks WHERE lifetime = ?`, life).Scan(&from, &version); err != nil ||
		from != "https://kass.example/i.png" || version != "v2" {
		t.Errorf("the icon is said to be from %q at %q (%v)", from, version, err)
	}
	if i := iconOf(t, fx, "kass"); !i.looked.owes("v2", time.Now()) {
		t.Errorf("Check again was forgotten: %+v", i)
	}
	_, _, page = get(t, c, fx.u("/apps/kass/settings"))
	pageHas(t, "found", page, esc(say("icon.found", "when", "3 hours ago")), `name="refresh"`)
	if strings.Contains(page, `name="remove"`) {
		t.Error("offers to remove an icon nobody set")
	}
}

// The worker does one look after another, passes over a stale one and
// outlives one that fails or panics.
func TestIconFinderWorks(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	last := make(chan struct{})
	web := &iconWeb{pics: map[string][]byte{"good.example": iconFile(t, 120, iconRed)},
		at: map[string]func(context.Context){"panics.example": func(context.Context) { panic("a site") }, "last.example": func(context.Context) { close(last) }}}
	fx.srv.iconHTTP = &http.Client{Transport: web}
	for _, app := range []string{"stale", "none", "panics", "good", "last"} {
		freshApp(t, fx, app)
		until := time.Now().Add(time.Hour)
		if app == "stale" {
			until = time.Now().Add(-time.Second)
		}
		fx.srv.queueIconLook(&Account{ID: OpsAccountID}, app, iconOf(t, fx, app), iconSite{app + ".example", "v2", until})
	}
	done := make(chan struct{})
	go func() { fx.srv.StartIconFinder(ctx); close(done) }()
	select {
	case <-last: // so the look before it is over
	case <-time.After(20 * time.Second):
		t.Fatal("the worker never came to the last look")
	}
	cancel()
	<-done
	if iconOf(t, fx, "good").Source != iconFound {
		t.Error("no icon found")
	}
	asked := strings.Join(web.asked, " ")
	for app, want := range map[string]bool{"stale": false, "none": true, "panics": true} {
		if strings.Contains(asked, app+".example") != want {
			t.Errorf("%s asked, want %v: %s", app, want, asked)
		}
	}
}

// A password is on the view of a copy here and of one on another box, by its
// record, and by the row alone where there is no record.
func TestViewSaysGated(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	ctx := context.Background()
	gated := func() map[string]bool {
		t.Helper()
		views, err := tb.fx.srv.assembleAppsNamed(ctx, tb.sqid, "Shop", []string{"shop"})
		if err != nil || len(views) != 1 {
			t.Fatal(len(views), err)
		}
		out := map[string]bool{}
		for _, rt := range views[0].Routes {
			out[rt.Host] = rt.Gated
		}
		tb.fx.srv.boxReports.invalidate()
		return out
	}
	if g := gated(); len(g) != 2 || g[localHost] || g[remoteHost] {
		t.Fatalf("before any password: %v", g)
	}
	reg, err := registry.Open(tb.fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(registry.Route{Host: "byhand.example.com", App: "shop", Account: tb.sqid, Kind: "instance", Gate: "$2a$10$x"}); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{localHost, remoteHost} {
		key := provision.RecordKey(tb.sqid, "shop", host)
		body, etag, err := tb.fx.rel.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		var rec map[string]any
		if err := json.Unmarshal(body, &rec); err != nil {
			t.Fatal(err)
		}
		rec["gate"] = "$2a$10$x"
		if body, err = json.Marshal(rec); err != nil {
			t.Fatal(err)
		}
		if _, err := tb.fx.rel.Put(ctx, key, body, etag); err != nil {
			t.Fatal(err)
		}
	}
	if g := gated(); !g[localHost] || !g[remoteHost] || !g["byhand.example.com"] {
		t.Errorf("with a password: %v", g)
	}
	if page := tb.page(t, "/apps/shop/settings"); strings.Contains(page, `name="refresh"`) || strings.Contains(page, esc(say("icon.auto"))) {
		t.Error("Settings offers to look for an icon behind a password")
	}
	acct := tb.account(t)
	life, _, err := tb.fx.st.AppLifetime(ctx, acct.ID, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tb.fx.st.startIconLook(ctx, iconLook{acct.ID, "shop", life, iconSite{version: "v3"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	res, err := tb.browser.PostForm(tb.fx.ts.URL+"/a/"+tb.sqid+"/apps/shop/icon", url.Values{"csrf": {sessionToken(t, tb.fx, tb.browser)}, "refresh": {"1"}})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if i, err := tb.fx.st.AppIconOf(ctx, acct.ID, "shop"); err != nil || i.looked.version != "v3" {
		t.Errorf("a refused Check again changed the last look: %+v (%v)", i.looked, err)
	}
	if page := tb.page(t, "/apps/shop/settings"); strings.Contains(page, esc(say("icon.looking", "app", "shop"))) {
		t.Error("says it is looking for an icon behind a password")
	}
}

// Check again is offered where there may be something to look at.
func TestMayHaveIcon(t *testing.T) {
	gated, worker, beta, other := up("a", "v2"), up("b", "v2"), up("c", "v2"), up("d", "v2")
	gated.Gated, worker.Kind, beta.Channel, other.Account = true, "sidecar", "beta", "zed"
	for name, tc := range map[string]struct {
		view *AppView
		want bool
	}{
		"nothing yet":               {stateApp(), true},
		"open":                      {stateApp(up("a", "v2")), true},
		"one of two open":           {stateApp(gated, up("b", "v2")), true},
		"behind a gate":             {stateApp(gated), false},
		"only workers":              {stateApp(worker), false},
		"open on beta alone":        {stateApp(beta), false},
		"open on beta, live gated":  {stateApp(gated, beta), false},
		"another account's is open": {stateApp(gated, other), false},
	} {
		if got := tc.view.mayHaveIcon("bab"); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
