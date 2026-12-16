package console

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/signin"
)

// The sign-in gate end to end (#852; spec §3, §6.3, §10; plan Task 18): the
// operator's handbook, a static app, signed in to by a member through the
// real console and the real edge. The console is the TLS fixture at
// https://console.test over s3fake; the box is a registry written by the
// provision reconciler's pair compare from the records in that bucket; the
// edge is edge.New over that registry with EnableStatic, served over TLS
// from the fixture's CA for every name under the apps domain, its sign-in
// clock the fixture's (pre-flight F1). Each person is one cookie-jarred
// browser, so the Secure, host-only __Host- cookies cross the real redirects
// between the two hosts. Nothing hands the mirror a serial: no agent runs,
// so the mirror's own serial read (every 4 s while the box holds a sign-in
// target, spec §6.3) is what carries a removal to the edge.

// sieWire watches the console's S3 traffic (signinFxOpts.S3Wrap), which the
// box and the edge read through too: it can drop the ordinary change-index
// bump, slows and times every member-list GET, and notes when the serial was
// written.
type sieWire struct {
	dropIndex atomic.Bool  // answer every change-index PUT 403
	dropped   atomic.Int64 // change-index PUTs dropped
	listDelay atomic.Int64 // added to each member-list GET, ns
	// fake is the fixture's clock, once it exists: serial writes are noted
	// on it too.
	fake atomic.Pointer[func() time.Time]
	// serialRead signals each serial GET (the mirror's own read), and
	// serialWrote each completed serial PUT.
	serialRead, serialWrote chan struct{}

	// capture records every PUT the console's store makes: key and body.
	capture atomic.Bool

	mu      sync.Mutex
	puts    []sieObject  // captured PUTs, in order
	serials []sieSerial  // completed serial PUTs
	lists   []sieListGet // completed member-list and serial GETs
}

// sieObject is one captured PUT: the request path (which names the
// object), the body as sent, and its Content-Encoding (the fixture's store
// sends none: a framed body would hide a signed envelope's payload, so the
// witness refuses one).
type sieObject struct {
	path, encoding string
	body           []byte
}

// sieSerial is one completed serial write, on the wall clock and on the
// fixture's.
type sieSerial struct{ at, on time.Time }

type sieListGet struct {
	serial bool // a serial GET (the mirror's own read), not a list GET
	at     time.Time
	dur    time.Duration
}

func (w *sieWire) wrap(next awss3.HTTPClient) awss3.HTTPClient { return sieDoer{next: next, w: w} }

func newSieWire() *sieWire {
	return &sieWire{serialRead: make(chan struct{}, 1), serialWrote: make(chan struct{}, 1)}
}

// waitSerialWrote waits for a serial write completed at or after at.
func (w *sieWire) waitSerialWrote(t *testing.T, at time.Time) sieSerial {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		w.mu.Lock()
		for _, s := range w.serials {
			if !s.at.Before(at) {
				w.mu.Unlock()
				return s
			}
		}
		w.mu.Unlock()
		select {
		case <-w.serialWrote:
		case <-deadline:
			t.Fatal("no serial write after the removal")
		}
	}
}

type sieDoer struct {
	next awss3.HTTPClient
	w    *sieWire
}

func (d sieDoer) Do(r *http.Request) (*http.Response, error) {
	p := r.URL.Path
	if r.Method == http.MethodPut && d.w.capture.Load() {
		// Every PUT is recorded, its name included, even an empty one: the
		// SDK leaves Body nil for a zero-length write.
		var raw []byte
		if r.Body != nil {
			var err error
			raw, err = io.ReadAll(r.Body)
			r.Body.Close()
			if err != nil {
				return nil, err
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
			r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(raw)), nil }
		}
		d.w.mu.Lock()
		d.w.puts = append(d.w.puts, sieObject{path: p, body: raw, encoding: r.Header.Get("Content-Encoding")})
		d.w.mu.Unlock()
	}
	switch {
	case r.Method == http.MethodPut && strings.HasSuffix(p, "/"+release.ChangeIndexKey) && d.w.dropIndex.Load():
		// The bump is lost on the way: the store's hook logs it and goes on.
		d.w.dropped.Add(1)
		const body = `<?xml version="1.0" encoding="UTF-8"?><Error><Code>AccessDenied</Code><Message>dropped by the witness</Message></Error>`
		return &http.Response{Status: "403 Forbidden", StatusCode: http.StatusForbidden, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
			Header: http.Header{"Content-Type": {"application/xml"}}, Body: io.NopCloser(strings.NewReader(body)),
			ContentLength: int64(len(body)), Request: r}, nil
	case r.Method == http.MethodGet && strings.Contains(p, "/"+signin.ListPrefix):
		start := time.Now()
		if delay := time.Duration(d.w.listDelay.Load()); delay > 0 {
			t := time.NewTimer(delay)
			select {
			case <-t.C:
			case <-r.Context().Done():
				t.Stop()
			}
		}
		res, err := d.next.Do(r)
		if err == nil {
			d.w.mu.Lock()
			d.w.lists = append(d.w.lists, sieListGet{at: time.Now(), dur: time.Since(start)})
			d.w.mu.Unlock()
		}
		return res, err
	case r.Method == http.MethodGet && strings.HasSuffix(p, "/"+release.SerialKey):
		// The mirror's own serial read: one store GET, counted in g too.
		start := time.Now()
		res, err := d.next.Do(r)
		if err == nil {
			d.w.mu.Lock()
			d.w.lists = append(d.w.lists, sieListGet{serial: true, at: time.Now(), dur: time.Since(start)})
			d.w.mu.Unlock()
			select {
			case d.w.serialRead <- struct{}{}:
			default:
			}
		}
		return res, err
	case r.Method == http.MethodPut && strings.HasSuffix(p, "/"+release.SerialKey):
		res, err := d.next.Do(r)
		if err == nil && res.StatusCode == http.StatusOK {
			s := sieSerial{at: time.Now()}
			if f := d.w.fake.Load(); f != nil {
				s.on = (*f)()
			}
			d.w.mu.Lock()
			d.w.serials = append(d.w.serials, s)
			d.w.mu.Unlock()
			select {
			case d.w.serialWrote <- struct{}{}:
			default:
			}
		}
		return res, err
	}
	return d.next.Do(r)
}

// captured is every PUT captured so far.
func (w *sieWire) captured() []sieObject {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.puts)
}

// serialAfter is the first serial write completed at or after at.
func (w *sieWire) serialAfter(t *testing.T, at time.Time) sieSerial {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range w.serials {
		if !s.at.Before(at) {
			return s
		}
	}
	t.Fatal("no serial write after the removal")
	return sieSerial{}
}

// slowestList is g: the slowest member-list or serial GET completed in
// [since, until] (spec §6.3's "one healthy store GET"), at least floor,
// with how many GETs and how many of them were serial reads.
func (w *sieWire) slowestList(since, until time.Time, floor time.Duration) (g time.Duration, n, serials int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	g = floor
	for _, l := range w.lists {
		if !l.at.Before(since) && !l.at.After(until) {
			n++
			g = max(g, l.dur)
			if l.serial {
				serials++
			}
		}
	}
	return g, n, serials
}

// sieBox is one platform box over the fixture's bucket: its registry, which
// the reconciler writes and the edge reads, and the edge serving it over
// TLS at every name under the apps domain.
type sieBox struct {
	fx   *signinFx
	reg  *registry.Registry
	dd   string
	view *provision.RecordView // an armed record view; nil: every pass walks
	e    *edge.Edge
	// servingAt is just before MarkServing: the mirror's worker, and so its
	// 30 s backstop ticker, start after it, so no backstop round completes
	// before servingAt + 30 s.
	servingAt time.Time
}

// newSieBox reconciles once, then starts the edge as the brief describes:
// edge.New, EnableStatic (which builds the sign-in mirror on the edge's
// clock, here fx's), a TLS listener with leafs from fx's CA, the dial table,
// and MarkServing once it listens (MF1), which starts the mirror.
func newSieBox(t *testing.T, fx *signinFx, armed bool) *sieBox {
	t.Helper()
	dd := t.TempDir()
	reg, err := registry.Open(filepath.Join(dd, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	b := &sieBox{fx: fx, reg: reg, dd: dd}
	store := fx.srv.cfg.Releases
	if armed {
		b.view = provision.NewRecordView(store, release.NewChangeWatch(store))
	}
	b.pass(t)
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.EnableStatic(store, fx.pub, filepath.Join(dd, "static-cache"))
	e.SetSigninClock(fx.clock.Now)
	// Cleanups run last-registered first: the listener closes, then the
	// mirror is stopped and joined, then the registry and the fixture go.
	t.Cleanup(e.StopSigninMirror)
	if run := e.ArmHomeMap(); run == nil {
		t.Fatal("the edge has no home map")
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	ts := newSigninTLSServer(t, fx.ca, e)
	fx.addDial(t, "*."+fx.appsDomain, ts.Listener.Addr().String())
	b.servingAt = time.Now()
	e.MarkServing()
	b.e = e
	return b
}

// begin is the start of a full pass: what it reads the bucket through. An
// armed box refreshes its view first and reads its snapshot.
func (b *sieBox) begin(t *testing.T) release.Store {
	t.Helper()
	store := b.fx.srv.cfg.Releases
	if b.view == nil {
		return store
	}
	if err := b.view.Refresh(context.Background()); err != nil {
		t.Fatalf("the box's view: %v", err)
	}
	sn := b.view.Snapshot()
	if sn == nil || !sn.Complete {
		t.Fatal("the box's view is not complete")
	}
	return sn.Store(store)
}

// end is the rest of the pass over what begin read: the reconcile, as a
// claims-off lifetimes box judges it, then the edge's reload.
func (b *sieBox) end(t *testing.T, s release.Store) {
	t.Helper()
	cfg := provision.ReconcileConfig{DataDir: b.dd, ReleasePub: b.fx.pub, Judge: provision.NewLifetimeJudge()}
	if err := provision.Reconcile(context.Background(), s, b.reg, cfg); err != nil {
		t.Fatalf("the box's reconcile: %v", err)
	}
	if b.e != nil {
		if err := b.e.Reload(); err != nil {
			t.Fatal(err)
		}
	}
}

// pass is one whole full pass.
func (b *sieBox) pass(t *testing.T) { b.end(t, b.begin(t)) }

// route is the box's row for host, nil for none.
func (b *sieBox) route(t *testing.T, host string) *registry.Route {
	t.Helper()
	rt, err := b.reg.Get(host)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

// waitRead waits until the edge's mirror has read sqid's list at revision
// rev or later.
func (b *sieBox) waitRead(t *testing.T, sqid string, rev uint64) {
	t.Helper()
	got := make(chan struct{}, 1)
	b.e.SigninMirror().OnGet(func(g edge.SigninGet) {
		if g.Account == sqid && g.Revision >= rev {
			select {
			case got <- struct{}{}:
			default:
			}
		}
	})
	defer b.e.SigninMirror().OnGet(nil)
	b.e.SigninMirror().ObserveSerial(time.Now().UnixNano()) // as a tick would, to start a round now
	select {
	case <-got:
	case <-time.After(30 * time.Second):
		t.Fatalf("the edge never read %s's list at revision %d", sqid, rev)
	}
}

// sieReached is the revocation taking effect at the edge: the first list
// GET of an account above a revision, timed when the mirror's OnGet hook
// runs, which is after the list was verified and installed for admission
// (SigninGet.At is read before both).
type sieReached struct {
	edge.SigninGet
	on, at time.Time // the fixture's clock and the wall clock, after install
}

// newList arms a watch for the first GET of sqid's list above revision
// above; the returned wait answers it.
func (b *sieBox) newList(t *testing.T, sqid string, above uint64) (wait func() sieReached) {
	t.Helper()
	got := make(chan sieReached, 1)
	b.e.SigninMirror().OnGet(func(g edge.SigninGet) {
		if g.Account == sqid && g.Revision > above {
			r := sieReached{SigninGet: g, on: b.fx.clock.Now(), at: time.Now()}
			select {
			case got <- r:
			default:
			}
		}
	})
	return func() sieReached {
		t.Helper()
		defer b.e.SigninMirror().OnGet(nil)
		select {
		case r := <-got:
			return r
		case <-time.After(time.Minute):
			t.Fatalf("the edge never read %s's list above revision %d", sqid, above)
			return sieReached{}
		}
	}
}

// waitReadAll waits until the mirror has read every account in sqids at a
// revision; with kick it starts a round itself first, by handing the mirror
// a serial no store holds (so its next own read sees the real one as moved).
func (b *sieBox) waitReadAll(t *testing.T, sqids []string, kick bool) {
	t.Helper()
	var mu sync.Mutex
	left := map[string]bool{}
	for _, a := range sqids {
		left[a] = true
	}
	all := make(chan struct{})
	b.e.SigninMirror().OnGet(func(g edge.SigninGet) {
		mu.Lock()
		defer mu.Unlock()
		if g.Revision > 0 && left[g.Account] {
			delete(left, g.Account)
			if len(left) == 0 {
				close(all)
			}
		}
	})
	defer b.e.SigninMirror().OnGet(nil)
	if kick {
		b.e.SigninMirror().ObserveSerial(time.Now().UnixNano())
	}
	select {
	case <-all:
	case <-time.After(time.Minute):
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("the edge never read the lists of %v", left)
	}
}

// listRevision is the revision the console last published for acct.
func sieListRevision(t *testing.T, st *Store, acct int64) uint64 {
	t.Helper()
	var rev uint64
	if err := st.db.QueryRow(`SELECT revision FROM signin_lists WHERE account_id = ?`, acct).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	return rev
}

// sieShip ships and promotes a static site for sqid's app on the stable
// channel, straight to the bucket as a deploy would.
func sieShip(t *testing.T, fx *signinFx, sqid, app string, files map[string]string) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tarball, err := edge.PackDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := release.Manifest{Schema: 1, App: app, Version: "v1", Kind: "static",
		Artifacts: map[string]release.Artifact{"site.tar.gz": {}}}
	ctx := context.Background()
	if err := release.Ship(ctx, fx.rel, sqid, m, map[string][]byte{"site.tar.gz": tarball}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, fx.rel, fx.priv, sqid, app, "stable", "v1"); err != nil {
		t.Fatal(err)
	}
}

const (
	sieHome       = "<h1>The handbook</h1>"
	sieOnboarding = "<h1>Onboarding</h1>"
	sieNext       = "/docs/onboarding.html?step=2"
)

var sieSite = map[string]string{"index.html": sieHome, "docs/onboarding.html": sieOnboarding}

// sieHop is one request a browser made and its answer.
type sieHop struct {
	code int
	url  *url.URL
	loc  string
}

// sieWalk GETs u as c and follows every redirect, as a browser does, and
// answers each hop and the last answer's status and body.
func sieWalk(t *testing.T, c *http.Client, u string) ([]sieHop, int, string) {
	t.Helper()
	var hops []sieHop
	for range 12 {
		res, err := c.Get(u)
		if err != nil {
			t.Fatalf("GET %s: %v", u, err)
		}
		raw, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		loc := res.Header.Get("Location")
		hops = append(hops, sieHop{code: res.StatusCode, url: res.Request.URL, loc: loc})
		if res.StatusCode < 300 || res.StatusCode > 399 || loc == "" {
			return hops, res.StatusCode, string(raw)
		}
		next, err := res.Request.URL.Parse(loc)
		if err != nil {
			t.Fatal(err)
		}
		u = next.String()
	}
	t.Fatalf("more than 12 redirects from %s", u)
	return nil, 0, ""
}

// sieWant checks each hop's status, host and path.
func sieWant(t *testing.T, what string, hops []sieHop, want ...string) {
	t.Helper()
	var got []string
	for _, h := range hops {
		got = append(got, fmt.Sprintf("%d %s%s", h.code, h.url.Host, h.url.Path))
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("%s: the browser went\n  %s\nwant\n  %s", what, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

var sieStartLink = regexp.MustCompile(`href="([^"]*/\.carlos/signin/start\?[^"]*)"`)

// sieSigninPage checks body is the edge's Sign-in page and answers its
// Sign in link, resolved on host.
func sieSigninPage(t *testing.T, what, host, body string) string {
	t.Helper()
	m := sieStartLink.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("%s: not the Sign-in page with its link:\n%s", what, body)
	}
	base := &url.URL{Scheme: "https", Host: host, Path: "/"}
	u, err := base.Parse(html.UnescapeString(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	return u.String()
}

// sieSignIn is a person clicking through: the app at next answers the
// Sign-in page, its link runs start, begin, key, authorize and callback, and
// the browser lands on next. It answers the final status and body.
func sieSignIn(t *testing.T, fx *signinFx, c *http.Client, who, next string) (int, string) {
	t.Helper()
	app := "https://" + fx.host + next
	hops, code, body := sieWalk(t, c, app)
	if code != http.StatusUnauthorized || len(hops) != 1 {
		t.Fatalf("%s: the app before signing in = %d after %d hops\n%s", who, code, len(hops), body)
	}
	start := sieSigninPage(t, who, fx.host, body)
	hops, code, body = sieWalk(t, c, start)
	console := strings.TrimPrefix(signinConsoleOrigin, "https://")
	path, _, _ := strings.Cut(next, "?")
	if code == http.StatusForbidden {
		sieWant(t, who, hops,
			"303 "+fx.host+"/.carlos/signin/start",
			"303 "+console+"/signin/begin",
			"303 "+fx.host+"/.carlos/signin/key",
			"403 "+console+"/signin/authorize")
		return code, body
	}
	sieWant(t, who, hops,
		"303 "+fx.host+"/.carlos/signin/start",
		"303 "+console+"/signin/begin",
		"303 "+fx.host+"/.carlos/signin/key",
		"303 "+console+"/signin/authorize",
		"303 "+fx.host+"/.carlos/signin/callback",
		"200 "+fx.host+path)
	if got := hops[len(hops)-1].url.RequestURI(); got != next {
		t.Fatalf("%s: landed on %q, want %q", who, got, next)
	}
	for _, ck := range c.Jar.Cookies(&url.URL{Scheme: "https", Host: fx.host, Path: "/"}) {
		if ck.Name == gate.SigninTxCookieName {
			t.Fatalf("%s: the tx cookie outlived the callback: %v", who, ck)
		}
	}
	return code, body
}

// siePass is the sign-in pass c holds for fx's host, verified; "" for none.
func siePass(t *testing.T, fx *signinFx, c *http.Client) (signin.Pass, string) {
	t.Helper()
	for _, ck := range c.Jar.Cookies(&url.URL{Scheme: "https", Host: fx.host, Path: "/"}) {
		if ck.Name == gate.SigninCookieName {
			p, err := signin.OpenPass(fx.pub, ck.Value)
			if err != nil {
				t.Fatalf("the browser's pass does not verify: %v", err)
			}
			return p, ck.Value
		}
	}
	return signin.Pass{}, ""
}

// sieGet is one GET of the app as c, no redirect followed.
func sieGet(t *testing.T, c *http.Client, u string) (int, string) {
	t.Helper()
	code, _, body := get(t, c, u)
	return code, body
}

// siePassword posts the password gate's form on host as c.
func siePassword(t *testing.T, c *http.Client, host, password string) (int, string) {
	t.Helper()
	code, _, body := postForm(t, c, "https://"+host+gate.LoginPath, url.Values{"password": {password}, "next": {"/"}})
	return code, body
}

// sieDrain runs the console's drain worker, as serve does, for the test.
func sieDrain(t *testing.T, srv *Server) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); srv.StartSigninDrain(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

// sieRemove removes address from fx's account through the Team page's
// removal, as the owner, with its step-up, and answers when the door
// answered: the times just before the request and after the answer.
func sieRemove(t *testing.T, sx *signinSetFx, owner *http.Client, ownerRaw, address string) (sent, done time.Time) {
	t.Helper()
	sent = time.Now()
	code, loc, body := postForm(t, owner, sx.ts.URL+"/a/"+sx.acct+"/members/remove",
		url.Values{"csrf": {csrfToken(ownerRaw)}, "address": {address}})
	if code == http.StatusSeeOther && !strings.HasPrefix(loc, "/") {
		sx.setUser(sx.owner)
		code, loc, body = completeStepUp(t, sx.consoleFixture, owner, loc)
	}
	if code != http.StatusSeeOther || loc != "/a/"+sx.acct+"/team" {
		t.Fatalf("the removal = %d -> %q\n%s", code, loc, body)
	}
	if role, _ := sx.st.Role(sx.acctID, address); role != "" {
		t.Fatalf("%s is still a %q", address, role)
	}
	return sent, time.Now()
}

// sieTicking makes fx's clock follow the wall clock from now until the
// returned stop: the edge's mirror schedules its own serial read on the
// clock it judges by (pre-flight F1), so on a clock that stands still its
// "4 s with no observation" never comes and only the 30 s backstop is
// left. It returns after the mirror's first own serial read on the moving
// clock, so the measurement starts on its steady schedule.
func sieTicking(t *testing.T, fx *signinFx, wire *sieWire) (stop func()) {
	t.Helper()
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		last := time.Now()
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-quit:
				return
			case <-tick.C:
				now := time.Now()
				fx.clock.Advance(now.Sub(last))
				last = now
			}
		}
	}()
	stop = sync.OnceFunc(func() { close(quit); <-done })
	t.Cleanup(stop)
	select {
	case <-wire.serialRead: // one from before the clock moved, if any
	default:
	}
	select {
	case <-wire.serialRead:
	case <-time.After(10 * time.Second):
		t.Fatal("the mirror made no serial read of its own on the moving clock")
	}
	return stop
}

// sieRefused wants the app refused to c now, with the Sign-in page, and
// answers when.
func sieRefused(t *testing.T, c *http.Client, u string) time.Time {
	t.Helper()
	code, body := sieGet(t, c, u)
	if code != http.StatusUnauthorized || !sieStartLink.MatchString(body) {
		t.Fatalf("the app once the list reached the edge = %d, want the Sign-in page\n%s", code, body)
	}
	return time.Now()
}

// sieWithin checks spec §6.3's bound on the fake clock: from the serial
// write after sent to the revocation in effect at the edge (the list naming
// the removal verified and installed), at most 4 s + g + 2·ceil(N/4)·g, g
// the slowest store GET inside that window (at least floor). At least one
// serial GET, the mirror's own read, must have completed inside it. With
// noBackstop the window must also end before the mirror's first backstop
// round could have run, so only the serial-triggered read can explain it.
func sieWithin(t *testing.T, wire *sieWire, box *sieBox, sent time.Time, reached sieReached, removedAt, refused time.Time, n int, floor time.Duration, noBackstop bool, load string) {
	t.Helper()
	moved := wire.serialAfter(t, sent)
	g, gets, serials := wire.slowestList(moved.at, reached.at, floor)
	bound := sieBound(n, g)
	took := reached.on.Sub(moved.on)
	t.Logf("N=%d: serial write to the revocation in effect %v on the fake clock (%v wall); door to refusal %v; g %v over %d store GETs (%d serial reads) in the window; bound %v%s",
		n, took, reached.at.Sub(moved.at), refused.Sub(removedAt), g, gets, serials, bound, load)
	if serials == 0 {
		t.Fatal("no serial read completed between the serial write and the revocation: the mirror's own read did not carry it")
	}
	if backstop := box.servingAt.Add(30 * time.Second); noBackstop && !reached.at.Before(backstop) {
		t.Fatalf("the revocation took effect %v after the edge started serving: a backstop round may have carried it", reached.at.Sub(box.servingAt))
	}
	if moved.on.IsZero() || took > bound {
		t.Fatalf("the revocation took effect at the edge %v after the serial moved, on the fake clock, want <= %v", took, bound)
	}
}

// sieBound is spec §6.3's removal bound, 4 s + g + 2·ceil(N/4)·g.
func sieBound(n int, g time.Duration) time.Duration {
	return 4*time.Second + g + time.Duration(2*((n+3)/4))*g
}

// TestSigninHandbookSignsIn is the slice's observable end (spec §11): the
// handbook, password-gated, becomes sign-in gated and a member reads it.
// Activation is the pass in flight plus one (spec §10, pre-flight F16) on an
// armed box whose ordinary change-index bump for the converge was dropped;
// a stranger meets the neutral refusal; a removed member is refused within
// the bound with the mirror's own serial read alone; gate off makes the app
// public and voids every pass.
func TestSigninHandbookSignsIn(t *testing.T) {
	wire := newSieWire()
	fx := newSigninFx(t, signinFxOpts{TLS: true, S3Wrap: wire.wrap})
	clock := fx.clock.Now
	wire.fake.Store(&clock)
	sx := &signinSetFx{signinFx: fx}
	sx.ownerTok = cliToken(t, fx.consoleFixture, fx.owner, "code-e2e-owner")
	sieShip(t, fx, fx.acct, fx.app, sieSite)
	box := newSieBox(t, fx, true)
	home := "https://" + fx.host + "/"

	// Public: anyone reads it.
	reader := newBrowser(t)
	if code, body := sieGet(t, reader, home); code != http.StatusOK || body != sieHome {
		t.Fatalf("the public handbook = %d %q", code, body)
	}

	// Password-gated through the instance door, which touches.
	fx.advance(t, time.Minute)
	fx.patchGate(t, sx.ownerTok, signinTestPassword)
	since := fx.stored(t).GateSince
	if since != fx.clock.Now().Unix() {
		t.Fatalf("the password door's touch stamped %d, want %d", since, fx.clock.Now().Unix())
	}
	box.pass(t)
	if code, _ := sieGet(t, reader, home); code != http.StatusUnauthorized {
		t.Fatalf("the password-gated handbook without the password = %d", code)
	}
	if code, _ := siePassword(t, reader, fx.host, signinTestPassword); code != http.StatusSeeOther {
		t.Fatalf("the password = %d", code)
	}
	if code, body := sieGet(t, reader, home); code != http.StatusOK || body != sieHome {
		t.Fatalf("with the password = %d %q", code, body)
	}

	// Set: refused at exactly 65 minutes, passes just after.
	fx.advance(t, time.Unix(since, 0).Add(65*time.Minute).Sub(fx.clock.Now()))
	code, _, a := sx.door(t, http.MethodPut, fx.app, sx.ownerTok)
	want := "the app needs its password gate on for 65 minutes, with nothing else changing. try again after " + signinTryAfter(since)
	if code != http.StatusConflict || a.Error != want {
		t.Fatalf("set at 65 minutes = %d %q, want %q", code, a.Error, want)
	}
	fx.advance(t, time.Second)
	if code, _, a = sx.door(t, http.MethodPut, fx.app, sx.ownerTok); code != http.StatusOK || a.State != "on" || !a.Pending {
		t.Fatalf("set at 65 minutes and a second = %d %+v", code, a)
	}

	// Activation (F16). A full pass is in flight (its view read before the
	// converge); the finisher converges with its ordinary change-index bump
	// dropped, publishes, makes the confirmed floored bump and the serial,
	// and completes.
	inFlight := box.begin(t)
	wire.dropIndex.Store(true)
	var floor uint64
	useFinishStage(t, func(app, stage string) error {
		if stage == "index" {
			wire.dropIndex.Store(false) // the confirmed bump of §5.2 step 2 goes through
			floor = uint64(fx.clock.Now().UnixNano())
		}
		return nil
	})
	if err := sx.finish(); err != nil {
		t.Fatalf("the finisher: %v", err)
	}
	wire.dropIndex.Store(false)
	if wire.dropped.Load() == 0 {
		t.Fatal("the converge made no ordinary change-index bump to drop")
	}
	if gen := fx.scopeGen(t); floor == 0 || gen < floor {
		t.Fatalf("the app's scope is %d, want the confirmed bump's floor %d or above", gen, floor)
	}
	if !sx.issuable(t) {
		t.Fatalf("the finished gate is %v", fx.gateRow(t, fx.app))
	}
	rec := fx.stored(t)
	if rec.SignIn == nil {
		t.Fatalf("the finished record has no sign-in gate: %+v", rec)
	}
	// The pass in flight ends on what it read: the old password still admits.
	box.end(t, inFlight)
	if rt := box.route(t, fx.host); rt == nil || rt.SignIn != "" {
		t.Fatalf("the pass in flight installed %+v", rt)
	}
	if code, body := sieGet(t, reader, home); code != http.StatusOK || body != sieHome {
		t.Fatalf("the old password before the next pass = %d %q", code, body)
	}
	// One more full pass: the confirmed bump makes the view read the record.
	box.pass(t)
	if rt := box.route(t, fx.host); rt == nil || rt.SignIn != rec.SignInColumn() || rt.Gate != rec.Gate {
		t.Fatalf("the next pass installed %+v, want the record's pair", rt)
	}
	box.waitRead(t, fx.acct, 1)
	if code, body := sieGet(t, reader, home); code != http.StatusUnauthorized || !sieStartLink.MatchString(body) {
		t.Fatalf("the old password's cookie after the next pass = %d\n%s", code, body)
	}
	if code, body := siePassword(t, reader, fx.host, signinTestPassword); code != http.StatusUnauthorized || !sieStartLink.MatchString(body) {
		t.Fatalf("the old password after the next pass = %d\n%s", code, body)
	}

	// A member signs in and reads the page.
	alice, _ := sx.browser(t, fx.member)
	if code, body := sieSignIn(t, fx, alice, fx.member, sieNext); body != sieOnboarding {
		t.Fatalf("alice signed in = %d %q", code, body)
	}
	pass, _ := siePass(t, fx, alice)
	if pass.Account != fx.acct || pass.App != fx.app || pass.Host != fx.host || pass.GID != rec.SignIn.GID {
		t.Fatalf("alice's pass %+v, want %s/%s on %s gid %s", pass, fx.acct, fx.app, fx.host, rec.SignIn.GID)
	}
	if code, body := sieGet(t, alice, home); code != http.StatusOK || body != sieHome {
		t.Fatalf("alice on the home page = %d %q", code, body)
	}
	// The owner too, whose pass gate off must void.
	owner, ownerRaw := sx.browser(t, fx.owner)
	if _, body := sieSignIn(t, fx, owner, fx.owner, "/"); body != sieHome {
		t.Fatalf("paul signed in: %q", body)
	}
	ownerPass, _ := siePass(t, fx, owner)

	// A stranger gets the neutral refusal, and the handbook stays shut.
	const stranger = "mallory@keymail.dev"
	mallory, _ := sx.browser(t, stranger)
	code, body := sieSignIn(t, fx, mallory, stranger, "/")
	if code != http.StatusForbidden || !strings.Contains(body, "You’re signed in as "+stranger+", which can’t open this site.") {
		t.Fatalf("the stranger = %d\n%s", code, body)
	}
	if p, _ := siePass(t, fx, mallory); p.SID != "" {
		t.Fatal("the stranger holds a pass")
	}
	if code, _ := sieGet(t, mallory, home); code != http.StatusUnauthorized {
		t.Fatalf("the stranger on the handbook = %d", code)
	}

	// alice is removed: refused within 4 s + g + 2·ceil(N/4)·g of the
	// serial's move on the fake clock, N = 1, with no tick handing the
	// mirror a serial. The clock stands still until the serial has moved,
	// then goes on exactly 4 s, the mirror's own-read threshold: only its
	// own serial read can bring the list, and nothing else moves the clock
	// while it does. A threshold above 4 s never reads, and fails here.
	sieDrain(t, fx.srv)
	wait := box.newList(t, fx.acct, sieListRevision(t, fx.st, fx.acctID))
	sent, removedAt := sieRemove(t, sx, owner, ownerRaw, fx.member)
	moved := wire.waitSerialWrote(t, sent)
	fx.clock.Advance(4 * time.Second)
	reached := wait()
	refused := sieRefused(t, alice, home)
	sieWithin(t, wire, box, sent, reached, removedAt, refused, 1, time.Millisecond, true, "")
	if took := reached.on.Sub(moved.on); took > 4*time.Second {
		t.Fatalf("the list reached the edge %v after the serial moved, with the clock moved 4 s", took)
	}
	if code, _ := sieGet(t, owner, home); code != http.StatusOK {
		t.Fatalf("paul after alice's removal = %d", code)
	}

	// Gate off: public, and every pass of that gate is void.
	fx.advance(t, time.Minute)
	sx.clear(t)
	if err := sx.finish(); err != nil {
		t.Fatalf("the finisher, off: %v", err)
	}
	box.pass(t)
	if rt := box.route(t, fx.host); rt == nil || rt.SignIn != "" || rt.Gate != "" {
		t.Fatalf("off: the box's row is %+v, want open", rt)
	}
	if code, body := sieGet(t, newBrowser(t), home); code != http.StatusOK || body != sieHome {
		t.Fatalf("off: a stranger with nothing = %d %q", code, body)
	}
	// On again: the gate's new gid refuses paul's pass, which nothing
	// else would (he is still a member and it has not expired).
	fx.advance(t, time.Minute)
	fx.patchGate(t, sx.ownerTok, signinTestPassword)
	since = fx.stored(t).GateSince
	fx.advance(t, time.Unix(since, 0).Add(65*time.Minute+time.Second).Sub(fx.clock.Now()))
	sx.set(t)
	if err := sx.finish(); err != nil {
		t.Fatalf("the finisher, on again: %v", err)
	}
	again := fx.stored(t).SignIn
	if again == nil || again.GID == ownerPass.GID {
		t.Fatalf("on again: the gate %+v kept the old gid %s", again, ownerPass.GID)
	}
	box.pass(t)
	box.waitRead(t, fx.acct, sieListRevision(t, fx.st, fx.acctID))
	if !box.e.SigninMirror().Admits(fx.acct, ownerPass.Sub, time.Unix(ownerPass.IAT, 0)) {
		t.Fatal("precondition: the list voids paul")
	}
	if code, _ := sieGet(t, owner, home); code != http.StatusUnauthorized {
		t.Fatalf("paul's pass from the gate turned off = %d", code)
	}
	if _, body := sieSignIn(t, fx, owner, fx.owner, "/"); body != sieHome {
		t.Fatalf("paul signed in again: %q", body)
	}
}

// TestSigninPurgeRecreateOldGid (spec §3.1, §5.2, §10 "Pass"): once a gated
// app is turned off, trashed and purged, its signin_gates row is gone; the
// app recreated under the same name and gated again has a new gid, and a
// pass from before refuses there, though its account, app, host, subject and
// lifetime all still match.
func TestSigninPurgeRecreateOldGid(t *testing.T) {
	sx := newSigninSetFx(t)
	fx := sx.signinFx
	sx.memberTok = ""
	sx.on(t)
	sieShip(t, fx, fx.acct, fx.app, sieSite)
	box := newSieBox(t, fx, false)
	box.waitRead(t, fx.acct, 1)
	home := "https://" + fx.host + "/"

	alice, _ := sx.browser(t, fx.member)
	if _, body := sieSignIn(t, fx, alice, fx.member, "/"); body != sieHome {
		t.Fatalf("alice signed in: %q", body)
	}
	old, _ := siePass(t, fx, alice)
	gid := fx.stored(t).SignIn.GID
	if old.GID != gid {
		t.Fatalf("alice's pass gid %s, the gate's %s", old.GID, gid)
	}

	// Off, trashed and purged.
	fx.advance(t, time.Minute)
	sx.clear(t)
	if err := sx.finish(); err != nil {
		t.Fatalf("the finisher, off: %v", err)
	}
	u := fx.ts.URL + "/api/cli/apps/" + fx.acct + "/" + fx.app + "/delete"
	if code, _, body := rawReq(t, http.MethodPost, u, sx.ownerTok, ""); code != http.StatusOK {
		t.Fatalf("trash the app = %d %s", code, body)
	}
	// The hourly sweep, once the cooloff is past.
	fx.srv.trashSweep(onCtx(t, fx.srv), time.Now().Add(release.TrashCooloff+time.Hour))
	if row := fx.gateRow(t, fx.app); row != nil {
		t.Fatalf("after the purge the signin_gates row is %v", row)
	}
	if life, err := fx.st.AppLife(fx.acctID, fx.app); err != nil || life != nil {
		t.Fatalf("after the purge the app is %+v %v", life, err)
	}
	box.pass(t)
	if rt := box.route(t, fx.host); rt != nil {
		t.Fatalf("after the purge the box still routes %+v", rt)
	}

	// Recreated under the same name, gated again.
	now := fx.clock.Now()
	if _, err := fx.st.CreateAppIn(fx.acctID, fx.app, fx.owner, now); err != nil {
		t.Fatal(err)
	}
	life, err := fx.st.AppLife(fx.acctID, fx.app)
	if err != nil || life == nil {
		t.Fatalf("app life: %v %v", life, err)
	}
	rec := provision.Record{Schema: 1, Host: fx.host, Slug: fx.app, App: fx.app, Account: fx.acct,
		Channel: "stable", Kind: "static", CreatedAt: now, CreatedBy: fx.owner}
	if _, err := fx.srv.createRecordWithLifetime(onCtx(t, fx.srv), testSigninHold(fx.srv), rec, life.Lifetime); err != nil {
		t.Fatalf("recreate the record: %v", err)
	}
	sieShip(t, fx, fx.acct, fx.app, sieSite)
	fx.gateApp(t, signinTestPassword)
	fx.advance(t, time.Minute)
	fx.stampedNow(t)
	fx.advance(t, 66*time.Minute)
	sx.on(t)
	fresh := fx.stored(t).SignIn
	if fresh == nil || fresh.GID == gid {
		t.Fatalf("the recreated app's gate %+v repeats the old gid %s", fresh, gid)
	}
	box.pass(t)
	box.waitRead(t, fx.acct, sieListRevision(t, fx.st, fx.acctID))

	// The old pass matches in everything but the gid, and is refused.
	if old.Account != fx.acct || old.App != fx.app || old.Host != fx.host || old.EXP <= fx.clock.Now().Unix() {
		t.Fatalf("precondition: the old pass %+v", old)
	}
	if !box.e.SigninMirror().Admits(fx.acct, old.Sub, time.Unix(old.IAT, 0)) {
		t.Fatal("precondition: the list voids alice")
	}
	if code, body := sieGet(t, alice, home); code != http.StatusUnauthorized || !sieStartLink.MatchString(body) {
		t.Fatalf("the old pass on the recreated app = %d\n%s", code, body)
	}
	if _, body := sieSignIn(t, fx, alice, fx.member, "/"); body != sieHome {
		t.Fatalf("alice signed in again: %q", body)
	}
	if p, _ := siePass(t, fx, alice); p.GID != fresh.GID {
		t.Fatalf("alice's new pass gid %s, want %s", p.GID, fresh.GID)
	}
}

// TestSigninSubjectKeyNeverPublished (spec §3.1, §10 "Subject"): through a
// member's sign-in at the edge, a watch-door pass and her removal, the
// subject key and the attempt key, in any encoding, are in no object the
// console's store wrote at any point of the test (every PUT, its object
// name and its body, kept even when a later PUT overwrote it), in no object
// left in the bucket, in no file of the box (its registry, the edge's
// cache), and in neither pass (the browser's and the watch door's). The
// published list names the member by subject only; no pass carries an
// address.
func TestSigninSubjectKeyNeverPublished(t *testing.T) {
	wire := newSieWire()
	wire.capture.Store(true) // from the fixture's first write on
	fx := &signinFlowFx{signinSetFx: newSigninSetFxWith(t, signinFxOpts{TLS: true, S3Wrap: wire.wrap})}
	fx.on(t)
	fx.alice, _ = fx.browser(t, fx.member)
	sieShip(t, fx.signinFx, fx.acct, fx.app, sieSite)
	box := newSieBox(t, fx.signinFx, false)
	box.waitRead(t, fx.acct, 1)
	if _, body := sieSignIn(t, fx.signinFx, fx.alice, fx.member, "/"); body != sieHome {
		t.Fatalf("alice signed in: %q", body)
	}
	_, browserPass := siePass(t, fx.signinFx, fx.alice)
	_, _, w := fx.watch(t, fx.memberTok, fx.host)
	if _, err := signin.OpenPass(fx.pub, w.Value); err != nil {
		t.Fatalf("the watch door's pass %+v: %v", w, err)
	}
	sub := signinSubOf(t, fx.st, fx.acct, fx.member)
	if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
		t.Fatal(err)
	}
	fx.advance(t, time.Second)
	if err := fx.srv.signinDrainAccount(context.Background(), fx.acctID); err != nil {
		t.Fatal(err)
	}
	box.waitRead(t, fx.acct, sieListRevision(t, fx.st, fx.acctID))

	subject, attempt := signinKeys(t, fx.st)
	if len(subject) != 32 || len(attempt) != 32 {
		t.Fatal("no sign-in keys")
	}
	var forms []string
	for _, k := range [][]byte{subject, attempt} {
		forms = append(forms, string(k), hex.EncodeToString(k), strings.ToUpper(hex.EncodeToString(k)),
			base64.StdEncoding.EncodeToString(k), base64.RawStdEncoding.EncodeToString(k),
			base64.URLEncoding.EncodeToString(k), base64.RawURLEncoding.EncodeToString(k))
	}
	leaks := func(where string, body []byte) {
		for i, f := range forms {
			if bytes.Contains(body, []byte(f)) {
				t.Errorf("%s holds the %s key (form %d)", where, []string{"subject", "attempt"}[i/7], i%7)
			}
		}
	}
	// object scans a stored object: its name, its body, and the payload of
	// a signed envelope, which is base64.
	lists := 0
	object := func(where, name string, body []byte) {
		leaks(where+" name "+name, []byte(name))
		leaks(where+" "+name, body)
		var env struct{ Payload string }
		if json.Unmarshal(body, &env) == nil && env.Payload != "" {
			if dec, err := base64.StdEncoding.DecodeString(env.Payload); err == nil {
				leaks("the payload of "+where+" "+name, dec)
				if strings.Contains(name, signin.ListPrefix) {
					lists++
					if bytes.Contains(dec, []byte("@")) {
						t.Errorf("the list %s names an address:\n%s", name, dec)
					}
				}
			}
		}
	}
	puts := wire.captured()
	for _, o := range puts {
		if o.encoding != "" {
			t.Fatalf("a PUT of %s was sent %s: the witness reads plain bodies only", o.path, o.encoding)
		}
		object("a PUT of", o.path, o.body)
	}
	if lists < 2 {
		t.Fatalf("captured %d list publications in %d PUTs, want the first list and the removal's", lists, len(puts))
	}
	bucket := wholeBucket(t, fx.rel)
	for k, body := range bucket {
		object("bucket object", k, []byte(body))
	}
	l, err := signin.OpenList(fx.pub, []byte(bucket[signin.ListKey(fx.acct)]), fx.acct)
	if err != nil {
		t.Fatal(err)
	}
	named := false
	for _, e := range l.Entries {
		named = named || e.Sub == sub
	}
	if !named {
		t.Fatalf("the published list does not name alice's subject %s: %+v", sub, l)
	}
	files := 0
	if err := filepath.WalkDir(box.dd, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err // directories, and the cache's current link to one
		}
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files++
		leaks("box file name "+p, []byte(p))
		leaks("box file "+p, body)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatal("the box wrote no files to scan")
	}
	for name, raw := range map[string]string{"the browser's pass": browserPass, "the watch door's pass": w.Value} {
		leaks(name, []byte(raw))
		payload, _, _ := strings.Cut(raw, ".")
		dec, err := base64.RawURLEncoding.DecodeString(payload)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if bytes.Contains(dec, []byte("@")) || bytes.Contains(dec, []byte(fx.member)) {
			t.Errorf("%s carries an address: %s", name, dec)
		}
		leaks(name+"'s payload", dec)
	}
}

// TestSigninRevocationLatencyUnderLoad (spec §6.3, §10 "Latency"): one box
// serving the 32 accounts the bound is stated for, each with a gated
// handbook, every member-list GET slowed to tens of milliseconds, and eight
// browsers reading the apps with passes throughout. A removal in one
// account is refused within 4 s + g + 2·ceil(N/4)·g of the serial's move,
// g the slowest list GET measured meanwhile, with the mirror's own serial
// read alone; no other pass is refused at any point.
func TestSigninRevocationLatencyUnderLoad(t *testing.T) {
	wire := newSieWire()
	fx := newSigninFx(t, signinFxOpts{TLS: true, S3Wrap: wire.wrap})
	clock := fx.clock.Now
	wire.fake.Store(&clock)
	sx := &signinSetFx{signinFx: fx}
	sx.ownerTok = cliToken(t, fx.consoleFixture, fx.owner, "code-e2e-load-owner")
	sx.memberTok = cliToken(t, fx.consoleFixture, fx.member, "code-e2e-load-member")
	ctx := context.Background()

	// Three instance-door calls per account on paul's one token: the doors'
	// budget is not what this test measures (apiruns_test.go does the same).
	fx.srv.cli.instances = newRateLimiter(1000, cliRateWindow)
	type acct struct {
		id                int64
		sqid, host, token string
	}
	accts := []acct{{fx.acctID, fx.acct, fx.host, sx.ownerTok}}
	for i := range 31 {
		id := int64(200 + i)
		sqid := domains.Sqid(id)
		now := fx.clock.Now()
		if err := fx.st.CreateAccount(id, sqid, fmt.Sprintf("Load %d", i), fx.owner, now); err != nil {
			t.Fatal(err)
		}
		if err := WriteAccountManifest(ctx, fx.rel, id, sqid, fmt.Sprintf("Load %d", i), now); err != nil {
			t.Fatal(err)
		}
		if _, err := fx.st.CreateAppIn(id, fx.app, fx.owner, now); err != nil {
			t.Fatal(err)
		}
		life, err := fx.st.AppLife(id, fx.app)
		if err != nil || life == nil {
			t.Fatalf("app life: %v %v", life, err)
		}
		host := fx.app + "." + sqid + "." + fx.appsDomain
		rec := provision.Record{Schema: 1, Host: host, Slug: fx.app, App: fx.app, Account: sqid,
			Channel: "stable", Kind: "static", CreatedAt: now, CreatedBy: fx.owner}
		if _, err := fx.srv.createRecordWithLifetime(onCtx(t, fx.srv), testSigninHold(fx.srv), rec, life.Lifetime); err != nil {
			t.Fatal(err)
		}
		accts = append(accts, acct{id, sqid, host, sx.ownerTok})
	}
	for _, a := range accts {
		sieShip(t, fx, a.sqid, fx.app, sieSite)
	}
	fx.advance(t, time.Minute)
	for _, a := range accts {
		u := fx.ts.URL + "/api/cli/apps/" + a.sqid + "/" + fx.app + "/instances/" + a.host
		if code, _, body := rawReq(t, http.MethodPatch, u, a.token, `{"gate":"`+signinTestPassword+`"}`); code != http.StatusOK {
			t.Fatalf("PATCH gate on %s = %d %s", a.host, code, body)
		}
	}
	fx.advance(t, 66*time.Minute)
	for _, a := range accts {
		u := fx.ts.URL + "/api/cli/apps/" + a.sqid + "/" + fx.app + "/signin-gate"
		if code, _, body := rawReq(t, http.MethodPut, u, a.token, ""); code != http.StatusOK {
			t.Fatalf("set on %s = %d %s", a.host, code, body)
		}
		if err := fx.srv.signinFinish(ctx, signinApp{a.id, fx.app}); err != nil {
			t.Fatalf("finish %s: %v", a.host, err)
		}
	}

	box := newSieBox(t, fx, false)
	routes, err := box.reg.List()
	if err != nil {
		t.Fatal(err)
	}
	targets := map[string]bool{}
	for _, rt := range routes {
		if rt.SignIn != "" {
			targets[rt.Account] = true
		}
	}
	if len(targets) != 32 {
		t.Fatalf("the box holds sign-in targets for %d accounts, want 32", len(targets))
	}
	// A pass for paul on every app, and alice's on the handbook, each
	// admitted once the mirror has read its list.
	type reader struct {
		host string
		ck   *http.Cookie
	}
	var readers []reader
	pass := func(token string, a acct) *http.Cookie {
		u := fx.ts.URL + "/api/cli/apps/" + a.sqid + "/" + fx.app + "/instances/" + a.host + "/signin-pass"
		code, _, body := rawReq(t, http.MethodPost, u, token, "")
		var p signinPassJSON
		if code != http.StatusOK || json.Unmarshal([]byte(body), &p) != nil || p.Value == "" {
			t.Fatalf("the watch door on %s = %d %s", a.host, code, body)
		}
		return &http.Cookie{Name: p.Name, Value: p.Value}
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	read := func(host string, ck *http.Cookie) (int, error) {
		req, err := http.NewRequest(http.MethodGet, "https://"+host+"/", nil)
		if err != nil {
			return 0, err
		}
		req.AddCookie(ck)
		res, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return res.StatusCode, nil
	}
	for _, a := range accts {
		readers = append(readers, reader{a.host, pass(a.token, a)})
	}
	aliceCk := pass(sx.memberTok, accts[0])
	var sqids []string
	for _, a := range accts {
		sqids = append(sqids, a.sqid)
	}
	box.waitReadAll(t, sqids, true)
	for _, r := range append(readers, reader{fx.host, aliceCk}) {
		if code, err := read(r.host, r.ck); err != nil || code != http.StatusOK {
			t.Fatalf("%s with its pass = %d %v", r.host, code, err)
		}
	}

	// The load: eight browsers over the 32 apps, until the measurement ends.
	wire.listDelay.Store(int64(40 * time.Millisecond))
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var served, refusedOthers, failed atomic.Int64
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pace := time.NewTicker(2 * time.Millisecond) // a busy box, not a benchmark
			defer pace.Stop()
			for j := i; ; j++ {
				select {
				case <-stop:
					return
				case <-pace.C:
				}
				r := readers[j%len(readers)]
				code, err := read(r.host, r.ck)
				switch {
				case err != nil:
					failed.Add(1)
				case code == http.StatusOK:
					served.Add(1)
				default:
					refusedOthers.Add(1)
				}
			}
		}()
	}
	stopLoad := sync.OnceFunc(func() { close(stop); wg.Wait() })
	t.Cleanup(stopLoad)

	sieDrain(t, fx.srv)
	owner, ownerRaw := sx.browser(t, fx.owner)
	stopTicking := sieTicking(t, fx, wire) // under load meanwhile
	// That own read found the real serial after the setup's kick and
	// started a round; let it end, so no round is in flight when the
	// removal lands and only the post-bump own read can carry it.
	box.waitReadAll(t, sqids, false)
	wait := box.newList(t, fx.acct, sieListRevision(t, fx.st, fx.acctID))
	sent, removedAt := sieRemove(t, sx, owner, ownerRaw, fx.member)
	reached := wait()
	code, err := read(fx.host, aliceCk)
	if err != nil || code != http.StatusUnauthorized {
		t.Fatalf("alice once the list reached the edge = %d %v", code, err)
	}
	refused := time.Now()
	box.waitReadAll(t, sqids, true) // and the load goes on through another whole round
	stopLoad()
	stopTicking()
	sieWithin(t, wire, box, sent, reached, removedAt, refused, len(accts), 40*time.Millisecond, false,
		fmt.Sprintf("; load: %d served, %d refused, %d failed", served.Load(), refusedOthers.Load(), failed.Load()))
	if served.Load() == 0 || refusedOthers.Load() != 0 || failed.Load() != 0 {
		t.Fatalf("the load: %d served, %d refused, %d failed; want every pass admitted throughout",
			served.Load(), refusedOthers.Load(), failed.Load())
	}
}
