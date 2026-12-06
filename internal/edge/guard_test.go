package edge

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/reqrec"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

func TestGuardModeFromEnv(t *testing.T) {
	for v, want := range map[string]guardMode{
		"":        guardCatalogue,
		"off":     guardOff,
		" Watch ": guardWatch,
		"block":   guardBlock,
		"bogus":   guardCatalogue,
	} {
		got := guardModeFromEnv(func(k string) string {
			if k == "CARLOS_EDGE_PROTECT" {
				return v
			}
			return ""
		})
		if got != want {
			t.Errorf("CARLOS_EDGE_PROTECT=%q: mode %d, want %d", v, got, want)
		}
	}
}

// guardRig is an edge over one route whose upstream and activator count what
// reached them, with a recorder that keeps every record.
type guardRig struct {
	e        *Edge
	rec      *memRecorder
	upstream *atomic.Int32
	act      *fakeActivator
	key      []byte
}

// guardEdge builds a guardRig over an instance route for app.test whose
// upstream answers status with body. hibernate puts the route behind a
// counting activator; armed installs a mesh key, so the codes are sealed.
func guardEdge(t *testing.T, hibernate, armed bool, status int, body string) *guardRig {
	t.Helper()
	g := &guardRig{rec: &memRecorder{}, upstream: new(atomic.Int32), act: &fakeActivator{}}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.upstream.Add(1)
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(backend.Close)
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "app.test", Kind: "instance", Addr: backend.Listener.Addr().String(),
		Status: "ready", Hibernate: hibernate, App: "shop"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, g.act)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	if armed {
		s := meshTestStore(t)
		if err := mintMeshKey(context.Background(), s); err != nil {
			t.Fatal(err)
		}
		m := newHomeMap(s, "annie")
		refreshHomeMap(t, m)
		e.homes.Store(m)
		g.key, _ = m.meshKeys()
	}
	e.EnableRequestRecords(g.rec)
	g.e = e
	return g
}

func (g *guardRig) get(path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	g.e.ServeHTTP(w, httptest.NewRequest("GET", "http://app.test"+path, nil))
	return w
}

// In watch mode every rule only watches: the probe goes through, the visitor
// gets the app's own answer, and the one record for it is a watch carrying
// that answer's status.
func TestGuardWatchForwards(t *testing.T) {
	g := guardEdge(t, false, false, http.StatusNotFound, "the app's own 404")
	g.e.guard = guardWatch
	w := g.get("/.env")
	if w.Code != 404 || w.Body.String() != "the app's own 404" || g.upstream.Load() != 1 {
		t.Fatalf("got %d %q, upstream %d", w.Code, w.Body.String(), g.upstream.Load())
	}
	if w.Header().Get("X-Carlos-Ref") != "" {
		t.Fatal("a watched request carried a reference code")
	}
	if len(g.rec.resp) != 0 || len(g.rec.match) != 1 {
		t.Fatalf("responses %d, matches %d; want 0 and 1", len(g.rec.resp), len(g.rec.match))
	}
	m := g.rec.match[0]
	if m.Kind != reqrec.KindWatch || m.Tier != reqrec.TierHard || m.RuleID != "hard.secrets.env" || m.Status != 404 || m.Ref != "" {
		t.Fatalf("match %+v", m)
	}
	if m.Fragment != ".env" || m.App != "shop" || m.Path != "/.env" {
		t.Fatalf("match %+v", m)
	}
}

// Review Focus 5: a watched probe that a sleeping app wakes for and answers
// 200 is one record, a watch, saying 200 and that it woke the app.
func TestGuardWatchRecordsUpstreamStatus(t *testing.T) {
	reg := openReg(t)
	rt := registry.Route{Host: "sleepy.example.com", Kind: "instance", Socket: t.TempDir() + "/x.sock", Status: "ready", Hibernate: true, App: "web"}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, wakingActivator{})
	if err != nil {
		t.Fatal(err)
	}
	rec := &memRecorder{}
	e.EnableRequestRecords(rec)
	e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://sleepy.example.com/wp-login.php", nil))
	if len(rec.resp) != 0 || len(rec.match) != 1 {
		t.Fatalf("responses %d, matches %d; want 0 and 1", len(rec.resp), len(rec.match))
	}
	m := rec.match[0]
	if m.Kind != reqrec.KindWatch || m.Status != 200 || !m.WokeKnown || !m.Woke || m.Ref != "" || m.RuleID != "probe.wordpress.wp-login" {
		t.Fatalf("match %+v", m)
	}
}

// In the default mode, from catalogue version 2, the hard tier blocks and the
// probe tier still only watches: /.env never reaches the app, /wp-login.php
// does and gets the app's own answer.
func TestGuardCatalogueBlocksHardWatchesProbe(t *testing.T) {
	g := guardEdge(t, false, false, http.StatusNotFound, "the app's own 404")
	if g.e.guard != guardCatalogue {
		t.Fatalf("guard mode %v, want the catalogue's", g.e.guard)
	}
	w := g.get("/.env")
	if w.Code != 404 || w.Header().Get("X-Carlos-Ref") == "" || strings.Contains(w.Body.String(), "the app's own 404") || g.upstream.Load() != 0 {
		t.Fatalf("/.env: %d %q, upstream %d; want the block page", w.Code, w.Body.String(), g.upstream.Load())
	}
	if m := g.rec.match[len(g.rec.match)-1]; m.Kind != reqrec.KindBlock || m.RuleID != "hard.secrets.env" {
		t.Fatalf("/.env: match %+v, want the hard block", m)
	}
	w = g.get("/wp-login.php")
	if w.Code != 404 || w.Body.String() != "the app's own 404" || w.Header().Get("X-Carlos-Ref") != "" || g.upstream.Load() != 1 {
		t.Fatalf("/wp-login.php: %d %q, upstream %d; want the app's answer", w.Code, w.Body.String(), g.upstream.Load())
	}
	if m := g.rec.match[len(g.rec.match)-1]; m.Kind != reqrec.KindWatch || m.RuleID != "probe.wordpress.wp-login" {
		t.Fatalf("/wp-login.php: match %+v, want the probe watch", m)
	}
}

// In block mode a hard-tier probe is answered here with the block page: a
// 404 whose body and header carry one sealed code naming the rule. Nothing
// behind the edge sees the request.
func TestGuardBlockMode(t *testing.T) {
	g := guardEdge(t, true, true, http.StatusOK, "app")
	g.e.guard = guardBlock
	w := g.get("/.git/config")
	if w.Code != 404 {
		t.Fatalf("status %d, want 404", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type %q", ct)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control %q", cc)
	}
	code := w.Header().Get("X-Carlos-Ref")
	want := "Not found.\n\nIf you expected a page here, send this reference to the site's owner: " + code
	if code == "" || strings.TrimSuffix(w.Body.String(), "\n") != want {
		t.Fatalf("code %q, body %q", code, w.Body.String())
	}
	ref, err := reqrec.ParseRef(code, g.key)
	if err != nil || !ref.Verified || ref.Tier != reqrec.TierHard || ref.RuleHash != reqrec.RuleHash("hard.secrets.git") {
		t.Fatalf("code %q: %+v %v", code, ref, err)
	}
	if g.upstream.Load() != 0 || g.act.served != 0 {
		t.Fatalf("upstream %d, activator %d; want neither called", g.upstream.Load(), g.act.served)
	}
	if len(g.rec.resp) != 0 || len(g.rec.match) != 1 {
		t.Fatalf("responses %d, matches %d; want 0 and 1", len(g.rec.resp), len(g.rec.match))
	}
	m := g.rec.match[0]
	if m.Kind != reqrec.KindBlock || m.Ref != code || m.Status != 404 || !m.WokeKnown || m.Woke || m.RuleID != "hard.secrets.git" {
		t.Fatalf("match %+v", m)
	}
}

// Block mode still never blocks a burst rule: an admin page is a normal
// thing to visit once, so it is forwarded and only watched.
func TestGuardBlockModeSparesBurst(t *testing.T) {
	g := guardEdge(t, false, false, http.StatusOK, "admin page")
	g.e.guard = guardBlock
	w := g.get("/admin")
	if w.Code != 200 || w.Body.String() != "admin page" || g.upstream.Load() != 1 {
		t.Fatalf("got %d %q, upstream %d", w.Code, w.Body.String(), g.upstream.Load())
	}
	if len(g.rec.resp) != 0 || len(g.rec.match) != 1 || g.rec.match[0].Kind != reqrec.KindWatch || g.rec.match[0].RuleID != "probe.admin.admin" {
		t.Fatalf("responses %+v, matches %+v", g.rec.resp, g.rec.match)
	}
}

// The guard answers before the password gate and before the cache: a probe
// on a gated route gets the block page rather than the login page, and a
// response cached for the probe's path is never served.
func TestGuardBeforeGateAndCache(t *testing.T) {
	cached := func(e *Edge, host string) {
		e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
		e.cache.Put(CacheKey{Host: host, Method: "GET", Path: "/.env"}, "", &CachedResponse{
			StatusCode: 200, Header: http.Header{"Content-Type": {"text/plain"}}, Body: []byte("cached secret"),
			StoredAt: time.Now(), TTL: time.Minute, Served: servedIdentity(e.current()[host].route),
		})
	}

	e, srv, _, _ := gatedEdge(t, &fakeActivator{}, false)
	e.guard = guardBlock
	cached(e, "gated.example.com")
	resp := doHost(t, srv, http.MethodGet, "gated.example.com", "/.env", "")
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 404 || resp.Header.Get("X-Carlos-Ref") == "" || strings.Contains(string(b), "cached secret") {
		t.Fatalf("gated route: %d ref %q body %q", resp.StatusCode, resp.Header.Get("X-Carlos-Ref"), b)
	}

	// An ungated route would serve the cached entry if the guard came after
	// the cache, so this is the half that shows the order.
	g := guardEdge(t, false, false, http.StatusOK, "app")
	g.e.guard = guardBlock
	cached(g.e, "app.test")
	w := g.get("/.env")
	if w.Code != 404 || w.Header().Get("X-Carlos-Ref") == "" || strings.Contains(w.Body.String(), "cached secret") {
		t.Fatalf("ungated route: %d %q", w.Code, w.Body.String())
	}
	// The control: with the guard off the same request is a cache hit, so
	// the entry above is one the cache would have served.
	g.e.guard = guardOff
	if w := g.get("/.env"); w.Body.String() != "cached secret" {
		t.Fatalf("control: %d %q, want the cached entry", w.Code, w.Body.String())
	}
}

// With protection off, a probe is an ordinary request: forwarded, and filed
// as a plain response.
func TestGuardOffDoesNothing(t *testing.T) {
	g := guardEdge(t, false, false, http.StatusNotFound, "the app's own 404")
	g.e.guard = guardOff
	w := g.get("/.env")
	if w.Code != 404 || w.Body.String() != "the app's own 404" || g.upstream.Load() != 1 {
		t.Fatalf("got %d %q, upstream %d", w.Code, w.Body.String(), g.upstream.Load())
	}
	if len(g.rec.resp) != 1 || len(g.rec.match) != 0 {
		t.Fatalf("responses %d, matches %d; want 1 and 0", len(g.rec.resp), len(g.rec.match))
	}
}

// A request delivered over a tunnel was already checked by the hub that
// forwarded it, which also records it, so this box neither blocks nor
// records it, even in block mode.
func TestGuardSkipsTunnelDelivered(t *testing.T) {
	g := guardEdge(t, false, false, http.StatusNotFound, "the app's own 404")
	g.e.guard = guardBlock
	w := httptest.NewRecorder()
	tunnelclient.Mark(g.e).ServeHTTP(w, httptest.NewRequest("GET", "http://app.test/.env", nil))
	if w.Code != 404 || w.Body.String() != "the app's own 404" || w.Header().Get("X-Carlos-Ref") != "" || g.upstream.Load() != 1 {
		t.Fatalf("got %d %q ref %q, upstream %d", w.Code, w.Body.String(), w.Header().Get("X-Carlos-Ref"), g.upstream.Load())
	}
	if len(g.rec.resp) != 0 || len(g.rec.match) != 0 {
		t.Fatalf("responses %d, matches %d; want none", len(g.rec.resp), len(g.rec.match))
	}
}

// outcomeActivator keeps the outcome of the request it serves, so a test can
// see what the guard left on it.
type outcomeActivator struct{ out *outcome }

func (a *outcomeActivator) ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) bool {
	a.out = outcomeFrom(r)
	w.WriteHeader(http.StatusOK)
	return true
}
func (a *outcomeActivator) RetireExcept(map[string]bool) {}
func (a *outcomeActivator) AdmitHeldLeg(context.Context, registry.Route) (HeldLeg, error) {
	return nil, errors.New("asleep")
}
func (a *outcomeActivator) HeldAdmissible(string) bool   { return false }
func (a *outcomeActivator) SetHeldWakeHook(func(string)) {}

// An ordinary request matches no rule: it is filed as a plain response and
// the guard leaves no verdict on it.
func TestGuardOrdinaryRequestUntouched(t *testing.T) {
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "app.test", Kind: "instance", Socket: t.TempDir() + "/x.sock", Status: "ready", Hibernate: true, App: "shop"}); err != nil {
		t.Fatal(err)
	}
	act := &outcomeActivator{}
	e, err := New(reg, act)
	if err != nil {
		t.Fatal(err)
	}
	rec := &memRecorder{}
	e.EnableRequestRecords(rec)
	e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://app.test/blog/post", nil))
	if len(rec.resp) != 1 || len(rec.match) != 0 {
		t.Fatalf("responses %d, matches %d; want 1 and 0", len(rec.resp), len(rec.match))
	}
	if act.out == nil || act.out.guard == nil || act.out.guard.verdict != nil {
		t.Fatalf("outcome %+v: want the guard run and no verdict", act.out)
	}
}

// fieldSink keeps the fields of every record a real reqrec.Recorder writes.
type fieldSink struct{ recs []map[string]string }

func (s *fieldSink) Edge(acct, app, host, level, msg string, f map[string]string) {
	s.recs = append(s.recs, f)
}
func (s *fieldSink) EdgeSummary(acct, app, host, level, msg string, f map[string]string) {}

// Review C1: a token in a watched probe's path must not reach the record by
// way of the fragment, in its own spelling or case-folded. The rules compare
// lower-cased text, and a folded token no longer looks mixed case to the
// redactor, so the fragment is only the part the rule matched, in the
// request's spelling. Through the real recorder, so this is what is stored.
func TestGuardFragmentKeepsNoToken(t *testing.T) {
	const token = "AbCd12_EfGh34_IjKl56_MnOp78"
	for _, tc := range []struct {
		name, path, frag string
		kind             reqrec.Kind
	}{
		{"underscores", "/wp-admin/" + token, "/wp-admin", reqrec.KindWatch},
		{"hyphens", "/WP-Admin/AbCd12-EfGh34-IjKl56-MnOp78", "/WP-Admin", reqrec.KindWatch},
		{"slashes", "/wp-admin/AbCd12/EfGh34/IjKl56/MnOp78", "/wp-admin", reqrec.KindWatch},
		{"under a segseq", "/Proc/Self/AbCd12_EfGh34_IjKl56_MnOp78", "Proc/Self", reqrec.KindBlock},
	} {
		g := guardEdge(t, false, false, http.StatusNotFound, "no")
		sink := &fieldSink{}
		g.e.EnableRequestRecords(reqrec.NewRecorder(sink, nil, nil))
		g.get(tc.path)
		if len(sink.recs) != 1 {
			t.Fatalf("%s: %d records, want 1", tc.name, len(sink.recs))
		}
		f := sink.recs[0]
		if f["kind"] != string(tc.kind) || f["frag"] != tc.frag {
			t.Fatalf("%s: kind %q frag %q, want %s and %q", tc.name, f["kind"], f["frag"], tc.kind, tc.frag)
		}
		for _, piece := range []string{"AbCd12", "EfGh34", "IjKl56", "MnOp78"} {
			for _, spelt := range []string{piece, strings.ToLower(piece)} {
				if strings.Contains(f["frag"], spelt) {
					t.Errorf("%s: frag %q keeps %q", tc.name, f["frag"], spelt)
				}
			}
		}
	}
}

// Review I2: a door caller is the platform, not a visitor, on the box its
// door is on and on the box a backhaul carried it to, where it arrives as a
// verified hop carrying the door mark. Neither is guarded, even in block
// mode. A door mark on anything but a verified hop is a header a client made
// up, and that request is guarded like any other.
func TestGuardSkipsDoorCalls(t *testing.T) {
	const probe = "/wp-login.php"
	served := func(t *testing.T, name string, g *guardRig, w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code != 200 || w.Header().Get("X-Carlos-Ref") != "" || g.upstream.Load() != 1 {
			t.Fatalf("%s: %d ref %q, upstream %d; want the app's answer", name, w.Code, w.Header().Get("X-Carlos-Ref"), g.upstream.Load())
		}
		if len(g.rec.match) != 0 || len(g.rec.resp) != 1 {
			t.Fatalf("%s: responses %d, matches %d; want 1 and 0", name, len(g.rec.resp), len(g.rec.match))
		}
	}
	blocked := func(t *testing.T, name string, g *guardRig, w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code != 404 || w.Header().Get("X-Carlos-Ref") == "" || g.upstream.Load() != 0 {
			t.Fatalf("%s: %d ref %q, upstream %d; want the block page", name, w.Code, w.Header().Get("X-Carlos-Ref"), g.upstream.Load())
		}
		if len(g.rec.match) != 1 || g.rec.match[0].Kind != reqrec.KindBlock || g.rec.match[0].RuleID != "probe.wordpress.wp-login" {
			t.Fatalf("%s: matches %+v", name, g.rec.match)
		}
	}
	serve := func(g *guardRig, r *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		g.e.ServeHTTP(w, r)
		return w
	}

	// The door on this box: serveDoor's mark on the context.
	g := guardEdge(t, false, false, http.StatusOK, "app")
	g.e.guard = guardBlock
	r := httptest.NewRequest("GET", "http://app.test"+probe, nil)
	owner := doorCaller{Account: release.RouteAccount(registry.Route{}), App: "shop"}
	r = r.WithContext(context.WithValue(r.Context(), doorCallerKey{}, owner))
	served(t, "local door call", g, serve(g, r))

	now := time.Now()
	hop := func(g *guardRig, auth string, door []string) *http.Request {
		r := httptest.NewRequest("GET", "http://app.test"+probe, nil)
		r.Header.Set(hopHeader, "1")
		if auth != "" {
			r.Header.Set(hopAuthHeader, auth)
		}
		if door != nil {
			r.Header[hopDoorHeader] = door
		}
		return r
	}

	// Backhauled from the box the door is on: a verified hop with the mark.
	g = guardEdge(t, false, true, http.StatusOK, "app")
	g.e.guard = guardBlock
	served(t, "forwarded door call", g, serve(g, hop(g, signHop(g.key, "app.test", now), []string{signHopDoor(g.key, "app.test", now)})))

	// The same mark on a hop that does not verify, or with no hop at all, is
	// a client's header. A verified hop without the mark is a visitor sent
	// on by another box.
	for _, tc := range []struct {
		name string
		req  func(g *guardRig) *http.Request
	}{
		{"door mark on an unverified hop", func(g *guardRig) *http.Request {
			return hop(g, "0:deadbeef", []string{signHopDoor(g.key, "app.test", now)})
		}},
		{"door mark with no hop", func(g *guardRig) *http.Request {
			r := httptest.NewRequest("GET", "http://app.test"+probe, nil)
			r.Header.Set(hopDoorHeader, signHopDoor(g.key, "app.test", now))
			return r
		}},
		{"door mark that does not verify", func(g *guardRig) *http.Request {
			return hop(g, signHop(g.key, "app.test", now), []string{"0:deadbeef"})
		}},
		{"verified hop without a door mark", func(g *guardRig) *http.Request {
			return hop(g, signHop(g.key, "app.test", now), nil)
		}},
	} {
		g := guardEdge(t, false, true, http.StatusOK, "app")
		g.e.guard = guardBlock
		blocked(t, tc.name, g, serve(g, tc.req(g)))
	}
}

// Review M1: the guard's per-request state is the struct alone. The mint
// function is bound once in New, not taken as a method value per request.
func TestGuardStateAllocs(t *testing.T) {
	g := guardEdge(t, false, false, http.StatusOK, "app")
	var keep *guardState
	// A switch map is set and the route is in it, so the lookup is paid for.
	rt := registry.Route{Host: "shop.example.com", Account: "bdk", App: "shop", Kind: "instance"}
	g.e.SetProtectionRecordOnly(map[string]bool{"bdk/shop": true})
	if n := testing.AllocsPerRun(100, func() { keep = g.e.newGuardState(rt) }); n != 1 {
		t.Fatalf("newGuardState allocates %v times, want 1 (the struct)", n)
	}
	if keep.mint == nil {
		t.Fatal("no mint function bound")
	}
	if !keep.recordOnly {
		t.Fatal("the app's record-only switch did not reach its guard state")
	}
}
