package edge

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/reqrec"
	"github.com/carlosframework/platform/internal/usage"
)

// The far catch and fill (edge asset cache design §5.1 to §5.5, §8; plan 3
// Task 6).
//
// Not acceptance: one far Edge with a real plan 2 store and a real home map,
// backhauling over real TLS (fakeHomeEdge) to a fake home that answers a fill
// with or without an acknowledgement, or, where a test needs the home's own
// entry, to a real home Edge with a fake policy (Task 5's laScene). Task 9 is
// the two-edge acceptance gate.

// farHome is the fake home: it runs app, and when ack is on and the request
// carries an assertion it answers with X-Carlos-Asset-Expires (expires()) and
// an acknowledgement signed with the deployment's mesh key. It checks nothing
// itself: what the far edge sent is asserted from fakeHomeEdge's record.
type farHome struct {
	key     []byte
	mu      sync.Mutex
	ack     bool
	expires func() int64
	app     http.HandlerFunc
}

func (h *farHome) set(f func(h *farHome)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f(h)
}

func (h *farHome) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	ack, expires, app := h.ack, h.expires, h.app
	h.mu.Unlock()
	if a := r.Header.Get(assetFillHeader); a != "" && ack {
		exp := expires()
		w.Header().Set(assetExpiresHeader, strconv.FormatInt(exp, 10))
		w.Header().Set(assetAckHeader, signAssetAck(h.key, a, exp))
	}
	app(w, r)
}

type farScene struct {
	e        *Edge
	m        *homeMap
	meshKey  []byte
	home     *farHome // nil when the home is a real Edge
	rec      *homeEdgeRecord
	eip      string
	store    *assetcache.Store
	meter    *UsageMeter
	offset   atomic.Int64 // the far clock minus real time, in nanoseconds
	dialPort atomic.Value // string: where the backhaul transport dials
}

// newFarScene is a far edge (box annie, serving locals) and a fake home
// (box betty) that homes laHost and publishes its asset block, acknowledging
// fills with an expiry an hour ahead.
func newFarScene(t *testing.T, app http.HandlerFunc, locals ...string) *farScene {
	t.Helper()
	var home *farHome
	s := newFarEdge(t, func(key []byte, _ *homeMap) http.Handler {
		home = &farHome{key: key, ack: true, app: app,
			expires: func() int64 { return time.Now().Add(time.Hour).Unix() }}
		return home
	}, locals...)
	s.home = home
	return s
}

// newFarEdge builds the far edge and a home answering with the handler mk
// returns, given the mesh key and the far edge's home map (whose store a real
// home shares for its keys).
func newFarEdge(t *testing.T, mk func(key []byte, m *homeMap) http.Handler, locals ...string) *farScene {
	t.Helper()
	e, m, key := hopEdge(t, "annie", locals...)
	rec, eip := fakeHomeEdge(t, mk(key, m))
	s := &farScene{e: e, m: m, meshKey: key, rec: rec, eip: eip, store: openLAStore(t), meter: NewUsageMeter()}
	// The production transport for the home, except that its dial reads the
	// port from the scene rather than the backhaulPort seam: concurrent
	// requests leave the transport finishing spare dials on its own
	// goroutines, which would otherwise read the seam while fakeHomeEdge's
	// cleanup puts it back.
	tr := e.backhaulTransport(eip)
	s.dialPort.Store(backhaulPort)
	dialer := &net.Dialer{Timeout: backhaulDialTimeout}
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, network, net.JoinHostPort(eip, s.dialPort.Load().(string)))
	}
	e.assets.Store(&assetState{store: s.store, now: func() time.Time { return time.Now().Add(time.Duration(s.offset.Load())) }})
	e.EnableUsage(s.meter)
	s.publish(t, time.Now())
	return s
}

// publish lands betty's edges file: laHost homed there, owned by abc/shop,
// catching /assets/ under generation laGen, confirmed at at.
func (s *farScene) publish(t *testing.T, at time.Time) {
	t.Helper()
	putJSON(t, s.m.s, "control/edges/betty.json", fmt.Sprintf(
		`{"v":1,"box":"betty","eip":%q,"hosts":{%q:{"role":"home","account":"abc","app":"shop",`+
			`"assets":{"paths":["/assets/"],"gen":%q,"at":%d,"primary":%q}}}}`,
		s.eip, laHost, laGen, at.Unix(), laHost))
	refreshHomeMap(t, s.m)
}

func (s *farScene) req(method, path string, hdr ...string) *http.Request {
	req := httptest.NewRequest(method, "http://"+laHost+path, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	return req
}

func (s *farScene) serve(req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.e.ServeHTTP(rec, req)
	return rec
}

func (s *farScene) do(t *testing.T, method, path string, hdr ...string) *httptest.ResponseRecorder {
	t.Helper()
	rec := s.serve(s.req(method, path, hdr...))
	wantNoAck(t, rec)
	return rec
}

func (s *farScene) get(t *testing.T, path string, hdr ...string) *httptest.ResponseRecorder {
	t.Helper()
	return s.do(t, http.MethodGet, path, hdr...)
}

// async serves req on its own goroutine.
func (s *farScene) async(req *http.Request) <-chan *httptest.ResponseRecorder {
	ch := make(chan *httptest.ResponseRecorder, 1)
	go func() { ch <- s.serve(req) }()
	return ch
}

func (s *farScene) key(path string) assetcache.Key {
	return assetcache.Key{Account: "abc", App: "shop", Gen: laGen, Host: laHost, Path: path}
}

func (s *farScene) row() (requests, bytes int64, ok bool) {
	row, ok := s.meter.Drain().Rows[laHost]
	return row.Requests, row.BytesOut, ok
}

// fillGate holds the first request a fake home sees until release, so
// waiters can join its fill. release is idempotent; register it with
// t.Cleanup after the scene, so that a failing test lets the held handler
// go before the home's server closes.
func fillGate() (first func() bool, started chan struct{}, wait func(), release func()) {
	started, proceed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var taken atomic.Bool
	return func() bool { return taken.CompareAndSwap(false, true) }, started,
		func() { <-proceed }, func() { once.Do(func() { close(proceed) }) }
}

func flightWaitersOf(e *Edge, id string) int {
	f := &e.assets.Load().flight
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.m[id]; c != nil {
		return c.waiters
	}
	return 0
}

// wantNoAck: the fill's acknowledgement and expiry never reach a client.
func wantNoAck(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	for _, h := range []string{assetAckHeader, assetExpiresHeader, assetFillHeader} {
		if v := rec.Header().Values(h); len(v) > 0 {
			t.Fatalf("the client received %s %q", h, v)
		}
	}
}

// ---- miss, hit, metering ----------------------------------------------------

func TestFarMissFillsThenHits(t *testing.T) {
	s := newFarScene(t, assetOK(laBody))
	first := s.get(t, "/assets/app.js")
	wantCache(t, first, "miss")
	if first.Code != 200 || first.Body.String() != laBody {
		t.Fatalf("miss = %d %q", first.Code, first.Body.String())
	}
	seen := s.rec.get()
	if seen.n != 1 || seen.hop != "1" || seen.method != http.MethodGet {
		t.Fatalf("the home saw %d request(s), hop %q, method %q; want one GET hop", seen.n, seen.hop, seen.method)
	}
	if !verifyHopEitherKey(s.meshKey, nil, laHost, seen.auth, time.Now()) {
		t.Fatalf("the fill's hop signature %q does not verify", seen.auth)
	}
	if _, ok := verifyAssetFill(s.meshKey, nil, laClaims("/assets/app.js"), seen.fill, time.Now()); !ok {
		t.Fatalf("the fill's assertion %q does not verify for %+v", seen.fill, laClaims("/assets/app.js"))
	}
	if _, ok := s.store.Get(s.key("/assets/app.js")); !ok {
		t.Fatal("the far edge stored nothing")
	}
	second := s.get(t, "/assets/app.js")
	wantCache(t, second, "hit")
	if second.Code != 200 || second.Body.String() != laBody {
		t.Fatalf("hit = %d %q", second.Code, second.Body.String())
	}
	if n := s.rec.get().n; n != 1 {
		t.Fatalf("the home saw %d requests, want 1", n)
	}
}

func TestFarHitDoesNotDialTheHome(t *testing.T) {
	s := newFarScene(t, assetOK(laBody))
	wantCache(t, s.get(t, "/assets/app.js"), "miss")
	// Pooled connections to the fake home go, so any backhaul would have to
	// dial; the dial counter now stands where the home was.
	s.e.backhaulTransports.Range(func(_, v any) bool {
		v.(*http.Transport).CloseIdleConnections()
		return true
	})
	_, dials := e2eDialCounter(t)
	s.dialPort.Store(backhaulPort)
	for i := 0; i < 3; i++ {
		wantCache(t, s.get(t, "/assets/app.js"), "hit")
	}
	if n := dials.Load(); n != 0 {
		t.Fatalf("%d backhaul dial(s) for hits, want none", n)
	}
	if n := s.rec.get().n; n != 1 {
		t.Fatalf("the home saw %d requests, want 1", n)
	}
}

func TestFarAcknowledgedFillIsMeteredOnceAtTheFarEdge(t *testing.T) {
	s := newFarScene(t, assetOK(laBody))
	wantCache(t, s.get(t, "/assets/app.js"), "miss")
	wantCache(t, s.get(t, "/assets/app.js"), "hit")
	row := s.meter.Drain().Rows[laHost]
	if row.Requests != 2 || row.BytesOut != int64(2*len(laBody)) {
		t.Fatalf("row = %+v, want the fill and the hit metered once each (%d bytes each)", row, len(laBody))
	}
	if row.Account != "abc" || row.App != "shop" {
		t.Fatalf("row owner = %s/%s, want the published owner abc/shop", row.Account, row.App)
	}
	if row.HopRequests != 0 {
		t.Fatalf("row = %+v: the far edge's own deliveries are not hops", row)
	}
}

func TestFarUnacknowledgedFillIsNotMeteredOrStored(t *testing.T) {
	s := newFarScene(t, assetOK(laBody, "X-App", "1"))
	s.home.set(func(h *farHome) { h.ack = false })
	for i := 0; i < 2; i++ {
		rec := s.get(t, "/assets/app.js")
		wantCache(t, rec, "bypass")
		if rec.Code != 200 || rec.Body.String() != laBody || rec.Header().Get("X-App") != "1" ||
			rec.Header().Get("Cache-Control") != "public, max-age=3600" {
			t.Fatalf("unacknowledged = %d %q %v, want the home's response unmodified", rec.Code, rec.Body.String(), rec.Header())
		}
	}
	if st := s.store.Stats(); st.Entries != 0 || st.Reserved != 0 {
		t.Fatalf("stored an unacknowledged fill: %+v", st)
	}
	if n := s.rec.get().n; n != 2 {
		t.Fatalf("the home saw %d requests, want 2", n)
	}
	if req, _, ok := s.row(); ok && req != 0 {
		t.Fatalf("the far edge metered %d unacknowledged response(s); the home meters them", req)
	}
}

// Review focus 5: a far edge whose clock is a few seconds off the home's uses
// the home's absolute expiry as given, for a fresh home entry and for one
// with ten minutes left of its hour (a far copy must expire when the home's
// does, never get a lifetime of its own).
func TestFarExpiryIsTheHomesDeadline(t *testing.T) {
	for _, left := range []time.Duration{time.Hour, 10 * time.Minute} {
		for _, off := range []time.Duration{5 * time.Second, -5 * time.Second} {
			t.Run(fmt.Sprintf("left=%v/off=%v", left, off), func(t *testing.T) {
				s := newFarScene(t, assetOK(laBody))
				s.offset.Store(int64(off))
				homeExp := time.Now().Add(left).Unix()
				s.home.set(func(h *farHome) { h.expires = func() int64 { return homeExp } })
				wantCache(t, s.get(t, "/assets/app.js"), "miss")
				ent, ok := s.store.Get(s.key("/assets/app.js"))
				if !ok {
					t.Fatal("nothing stored")
				}
				if got := ent.Meta.Expires.Unix(); got != homeExp {
					t.Fatalf("stored expiry %d, want the home's %d (far clock %v off)", got, homeExp, off)
				}
				hit := s.get(t, "/assets/app.js")
				wantCache(t, hit, "hit")
				// Age is the lifetime (max-age=3600) less what is left by this
				// edge's clock: the skew plus however much the home had used.
				want := max(int((time.Hour-left+off)/time.Second), 0)
				age, err := strconv.Atoi(hit.Header().Get("Age"))
				if err != nil || age < want-2 || age > want+2 {
					t.Fatalf("Age = %q, want about %d", hit.Header().Get("Age"), want)
				}
			})
		}
	}
}

func TestFarZeroExpiryIsMeteredNotStored(t *testing.T) {
	s := newFarScene(t, assetOK(laBody))
	s.home.set(func(h *farHome) { h.expires = func() int64 { return 0 } })
	rec := s.get(t, "/assets/app.js")
	wantCache(t, rec, "bypass")
	if rec.Body.String() != laBody {
		t.Fatalf("body = %q", rec.Body.String())
	}
	if st := s.store.Stats(); st.Entries != 0 || st.Reserved != 0 {
		t.Fatalf("stored a zero-expiry fill: %+v", st)
	}
	if req, n, _ := s.row(); req != 1 || n != int64(len(laBody)) {
		t.Fatalf("metered %d request(s) %d bytes, want the acknowledged response once", req, n)
	}
}

// The far edge stores under its own admission too: a home that claims a
// response with Set-Cookie is storable is not believed.
func TestFarOwnAdmissionStillRefuses(t *testing.T) {
	s := newFarScene(t, assetOK(laBody, "Set-Cookie", "a=1"))
	rec := s.get(t, "/assets/app.js")
	wantCache(t, rec, "bypass")
	if st := s.store.Stats(); st.Entries != 0 {
		t.Fatalf("stored a Set-Cookie response: %+v", st)
	}
	if req, _, _ := s.row(); req != 1 {
		t.Fatalf("metered %d, want the acknowledged response once", req)
	}
}

// D2: AssetsFor's freshness, both bounds, consumed as is.
func TestFarStaleAtForwards(t *testing.T) {
	for _, tc := range []struct {
		name   string
		at     time.Duration
		caught bool
	}{
		{"61 minutes old", -61 * time.Minute, false},
		{"6 minutes ahead", 6 * time.Minute, false},
		{"4 minutes ahead", 4 * time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newFarScene(t, assetOK(laBody))
			s.publish(t, time.Now().Add(tc.at))
			rec := s.get(t, "/assets/app.js")
			if rec.Code != 200 || rec.Body.String() != laBody {
				t.Fatalf("= %d %q, want the home's answer", rec.Code, rec.Body.String())
			}
			seen := s.rec.get()
			if tc.caught {
				wantCache(t, rec, "miss")
				if seen.fill == "" {
					t.Fatal("not filled")
				}
				return
			}
			if seen.n != 1 || seen.fill != "" || seen.hop != "1" {
				t.Fatalf("home saw n=%d fill=%q hop=%q, want one plain hop", seen.n, seen.fill, seen.hop)
			}
			if got := rec.Header().Get("Carlos-Cache"); got != "" {
				t.Fatalf("Carlos-Cache = %q on a plain backhaul", got)
			}
			if st := s.store.Stats(); st.Entries != 0 {
				t.Fatalf("stored %+v", st)
			}
		})
	}
}

// D13: before the home map's first hosts read, no disk answer and today's
// unresolved-host behaviour; after it, the warm entry serves.
func TestFarServesNothingBeforeTheFirstHomeMapRead(t *testing.T) {
	s := newFarScene(t, assetOK(laBody))
	wantCache(t, s.get(t, "/assets/app.js"), "miss")
	fresh := newHomeMap(s.m.s, "annie")
	s.e.homes.Store(fresh)
	rec := s.get(t, "/assets/app.js")
	if rec.Code != http.StatusNotFound || rec.Header().Get("Carlos-Cache") != "" {
		t.Fatalf("before the first read = %d (Carlos-Cache %q), want the unknown-host 404", rec.Code, rec.Header().Get("Carlos-Cache"))
	}
	refreshHomeMap(t, fresh)
	wantCache(t, s.get(t, "/assets/app.js"), "hit")
	if n := s.rec.get().n; n != 1 {
		t.Fatalf("the home saw %d requests, want 1", n)
	}
}

func TestFarFillCarriesNoCookie(t *testing.T) {
	s := newFarScene(t, assetOK(laBody))
	s.get(t, "/assets/app.js", "Cookie", "session=secret", "Authorization", "Bearer secret",
		"X-Custom", "1", "User-Agent", "browser/1", "Accept", "*/*", "Accept-Encoding", "gzip",
		"Referer", "https://elsewhere.test/")
	h := s.rec.get().header
	for _, name := range []string{"Cookie", "Authorization", "X-Custom", "Referer"} {
		if v := h.Get(name); v != "" {
			t.Errorf("the home received %s %q on a fill", name, v)
		}
	}
	if h.Get("User-Agent") != "browser/1" || h.Get("Accept") != "*/*" || h.Get("Accept-Encoding") != "identity" {
		t.Fatalf("allow-listed headers = UA %q Accept %q AE %q", h.Get("User-Agent"), h.Get("Accept"), h.Get("Accept-Encoding"))
	}
}

func TestClientSentFillHeaderIsStripped(t *testing.T) {
	var seenLocal atomic.Value
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenLocal.Store(r.Header.Get(assetFillHeader) + "|" + r.Header.Get(assetAckHeader) + "|" + r.Header.Get(assetExpiresHeader))
		io.WriteString(w, "local")
	}))
	t.Cleanup(local.Close)
	s := newFarScene(t, assetOK(laBody))
	if err := s.e.reg.Upsert(registry.Route{Host: "local.test", Kind: "service", Addr: local.Listener.Addr().String(), Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	forged := signAssetFill(s.meshKey, laClaims("/index.html"), time.Now())
	vocab := []string{assetFillHeader, forged, assetAckHeader, "forged", assetExpiresHeader, "4102444800"}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://local.test/", nil)
	for i := 0; i+1 < len(vocab); i += 2 {
		req.Header.Set(vocab[i], vocab[i+1])
	}
	s.e.ServeHTTP(rec, req)
	if got, _ := seenLocal.Load().(string); got != "||" {
		t.Fatalf("a local app received the asset vocabulary %q", got)
	}

	s.get(t, "/index.html", vocab...)
	if seen := s.rec.get(); seen.fill != "" || seen.header.Get(assetAckHeader) != "" || seen.header.Get(assetExpiresHeader) != "" {
		t.Fatalf("a plain backhaul carried the client's vocabulary: fill %q headers %v", seen.fill, seen.header)
	}

	clientFill := signAssetFill(s.meshKey, laClaims("/assets/app.js"), time.Now().Add(-time.Second))
	wantCache(t, s.get(t, "/assets/app.js", assetFillHeader, clientFill), "miss")
	if seen := s.rec.get(); seen.fill == clientFill || len(seen.header.Values(assetFillHeader)) != 1 {
		t.Fatalf("the fill carried the client's assertion: %q", seen.header.Values(assetFillHeader))
	}
}

// The exact-remote precedence branch: this box's route catch-all would serve
// shop.example.com, but betty homes it exactly. The second asset request is
// a far hit, answered by neither the local backend nor the home.
func TestFarCatchesBehindALocalWildcard(t *testing.T) {
	s := newFarScene(t, assetOK(laBody), "*.example.com")
	if _, ok := s.e.lookupUpstreamPath(laHost, "/assets/app.js"); !ok {
		t.Fatal("precondition: the local catch-all must match")
	}
	first := s.get(t, "/assets/app.js")
	wantCache(t, first, "miss")
	if first.Body.String() != laBody {
		t.Fatalf("miss body = %q, want the home's", first.Body.String())
	}
	second := s.get(t, "/assets/app.js")
	wantCache(t, second, "hit")
	if second.Body.String() != laBody {
		t.Fatalf("hit body = %q", second.Body.String())
	}
	if n := s.rec.get().n; n != 1 {
		t.Fatalf("the home saw %d requests, want 1", n)
	}
	if b := s.get(t, "/assets/app.js", "X-Probe", "1").Body.String(); strings.HasPrefix(b, "xff=") {
		t.Fatalf("the local catch-all answered a caught path: %q", b)
	}
}

func TestDoorCallerAndVerifiedHopAreNeverCaught(t *testing.T) {
	s := newFarScene(t, assetOK(laBody))
	wantCache(t, s.get(t, "/assets/app.js"), "miss")

	req := s.req(http.MethodGet, "/assets/app.js")
	req = req.WithContext(context.WithValue(req.Context(), doorCallerKey{}, doorCaller{Account: "abc", App: "shop"}))
	door := s.serve(req)
	if door.Header().Get("Carlos-Cache") != "" || door.Body.String() != laBody {
		t.Fatalf("door call = %d Carlos-Cache %q %q, want the home's plain answer", door.Code, door.Header().Get("Carlos-Cache"), door.Body.String())
	}
	if seen := s.rec.get(); seen.n != 2 || seen.fill != "" {
		t.Fatalf("the door call reached the home %d times (fill %q), want a plain backhaul", seen.n-1, seen.fill)
	}

	hop := s.do(t, http.MethodGet, "/assets/app.js", hopHeader, "1", hopAuthHeader, signHop(s.meshKey, laHost, time.Now()))
	if hop.Code != http.StatusServiceUnavailable || hop.Header().Get("Carlos-Cache") != "" {
		t.Fatalf("arrived hop = %d Carlos-Cache %q, want the stale-map refusal", hop.Code, hop.Header().Get("Carlos-Cache"))
	}
	if n := s.rec.get().n; n != 2 {
		t.Fatalf("the home saw %d requests, want 2", n)
	}
}

func TestFarUpgradeUnderAPrefixIsBackhauledIntact(t *testing.T) {
	s := newFarScene(t, func(w http.ResponseWriter, r *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		if buf.Flush() != nil {
			return
		}
		line, err := buf.ReadString('\n')
		if err != nil {
			return
		}
		buf.WriteString("home:" + line)
		buf.Flush()
	})
	srv := httptest.NewServer(s.e)
	t.Cleanup(srv.Close)
	c, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "GET /assets/socket HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", laHost)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Carlos-Cache") != "" {
		t.Fatalf("handshake = %d Carlos-Cache %q, want an untouched 101", resp.StatusCode, resp.Header.Get("Carlos-Cache"))
	}
	fmt.Fprint(c, "ping\n")
	if line, err := br.ReadString('\n'); err != nil || line != "home:ping\n" {
		t.Fatalf("echo = %q %v", line, err)
	}
	seen := s.rec.get()
	if seen.header.Get("Upgrade") != "websocket" || seen.fill != "" {
		t.Fatalf("the home saw Upgrade %q fill %q, want the upgrade intact and no fill", seen.header.Get("Upgrade"), seen.fill)
	}
}

// ---- the initiating request ---------------------------------------------------

func TestFarColdMissAnswersARangeFromTheEntry(t *testing.T) {
	s := newFarScene(t, assetOK(laBody, "ETag", `"e1"`))
	rec := s.get(t, "/assets/app.js", "Range", "bytes=0-6")
	wantCache(t, rec, "miss")
	if rec.Code != http.StatusPartialContent || rec.Body.String() != laBody[:7] {
		t.Fatalf("cold range = %d %q, want 206 %q", rec.Code, rec.Body.String(), laBody[:7])
	}
	if got := s.rec.get().header.Get("Range"); got != "" {
		t.Fatalf("the fill forwarded Range %q", got)
	}
	wantCache(t, s.get(t, "/assets/app.js"), "hit")
	if n := s.rec.get().n; n != 1 {
		t.Fatalf("the home saw %d requests, want 1", n)
	}
	if req, n, _ := s.row(); req != 2 || n != int64(7+len(laBody)) {
		t.Fatalf("metered %d requests %d bytes, want the range and the hit as delivered", req, n)
	}
}

func TestFarColdHeadIsBuffered(t *testing.T) {
	t.Run("stored", func(t *testing.T) {
		s := newFarScene(t, assetOK(laBody))
		rec := s.do(t, http.MethodHead, "/assets/app.js")
		wantCache(t, rec, "miss")
		if rec.Code != 200 || rec.Body.Len() != 0 {
			t.Fatalf("cold HEAD = %d with %d bytes", rec.Code, rec.Body.Len())
		}
		if got := rec.Header().Get("ETag"); got != bodyETag(laBody) {
			t.Fatalf("cold HEAD ETag = %q, want the fallback %q: it was not answered from the entry", got, bodyETag(laBody))
		}
		if m := s.rec.get().method; m != http.MethodGet {
			t.Fatalf("the fill was a %s, want GET", m)
		}
		wantCache(t, s.get(t, "/assets/app.js"), "hit")
	})
	t.Run("unacknowledged", func(t *testing.T) {
		s := newFarScene(t, assetOK(laBody))
		s.home.set(func(h *farHome) { h.ack = false })
		rec := s.do(t, http.MethodHead, "/assets/app.js")
		wantCache(t, rec, "bypass")
		if rec.Code != 200 || rec.Body.Len() != 0 {
			t.Fatalf("unacknowledged HEAD = %d with %d bytes", rec.Code, rec.Body.Len())
		}
	})
}

// The fallback ETag is the body's sha256 on every edge: with a real home, the
// home's entry and the far entry carry the same value.
func TestFarFallbackETagMatchesTheHomes(t *testing.T) {
	var home *laScene
	s := newFarEdge(t, func(key []byte, m *homeMap) http.Handler {
		home = newLAScene(t, assetOK(laBody))
		hm := newHomeMap(m.s, "betty")
		refreshHomeMap(t, hm)
		home.e.homes.Store(hm)
		return home.e
	})
	wantCache(t, s.get(t, "/assets/app.js"), "miss")
	homeEnt, ok := home.store.Get(home.key("/assets/app.js", ""))
	if !ok {
		t.Fatal("the home stored nothing")
	}
	farEnt, ok := s.store.Get(s.key("/assets/app.js"))
	if !ok {
		t.Fatal("the far edge stored nothing: the real home's acknowledgement was not accepted")
	}
	if h, f := homeEnt.Meta.Header.Get("ETag"), farEnt.Meta.Header.Get("ETag"); h != f || f != bodyETag(laBody) {
		t.Fatalf("home ETag %q, far ETag %q, want both %q", h, f, bodyETag(laBody))
	}
	if homeEnt.Meta.Expires.Unix() != farEnt.Meta.Expires.Unix() {
		t.Fatalf("home expiry %v, far expiry %v", homeEnt.Meta.Expires, farEnt.Meta.Expires)
	}
}

// ---- coalescing ---------------------------------------------------------------

func TestFarCoalescedWaitersGetTheEntry(t *testing.T) {
	first, started, hold, release := fillGate()
	s := newFarScene(t, func(w http.ResponseWriter, r *http.Request) {
		if first() {
			close(started)
			hold()
		}
		assetOK(laBody)(w, r)
	})
	t.Cleanup(release)
	leader := s.async(s.req(http.MethodGet, "/assets/app.js"))
	<-started
	var waiters []<-chan *httptest.ResponseRecorder
	for i := 0; i < 3; i++ {
		waiters = append(waiters, s.async(s.req(http.MethodGet, "/assets/app.js")))
	}
	id := s.key("/assets/app.js").ID()
	laWaitFor(t, "three waiters", func() bool { return flightWaitersOf(s.e, id) == 3 })
	release()
	lead := <-leader
	wantNoAck(t, lead)
	wantCache(t, lead, "miss")
	if lead.Body.String() != laBody {
		t.Fatalf("leader body = %q", lead.Body.String())
	}
	for _, ch := range waiters {
		rec := <-ch
		wantNoAck(t, rec)
		wantCache(t, rec, "hit")
		if rec.Body.String() != laBody {
			t.Fatalf("waiter body = %q", rec.Body.String())
		}
	}
	if n := s.rec.get().n; n != 1 {
		t.Fatalf("the home saw %d requests, want 1", n)
	}
	if req, n, _ := s.row(); req != 4 || n != int64(4*len(laBody)) {
		t.Fatalf("metered %d requests %d bytes, want every delivery once", req, n)
	}
}

func TestFarRefusedFillReachesOnlyTheInitiator(t *testing.T) {
	for _, mode := range []string{"set-cookie", "unacknowledged"} {
		t.Run(mode, func(t *testing.T) {
			first, started, hold, release := fillGate()
			s := newFarScene(t, func(w http.ResponseWriter, r *http.Request) {
				if first() {
					close(started)
					hold()
				}
				acc := r.Header.Get("Accept")
				w.Header().Set("Content-Type", "application/javascript")
				w.Header().Set("Cache-Control", "public, max-age=3600")
				w.Header().Set("Set-Cookie", "for="+acc)
				io.WriteString(w, "for "+acc)
			})
			t.Cleanup(release)
			if mode == "unacknowledged" {
				s.home.set(func(h *farHome) { h.ack = false })
			} else {
				s.home.set(func(h *farHome) { h.expires = func() int64 { return 0 } })
			}
			leader := s.async(s.req(http.MethodGet, "/assets/app.js", "Accept", "text/a0"))
			<-started
			var waiters []<-chan *httptest.ResponseRecorder
			for i := 1; i <= 3; i++ {
				waiters = append(waiters, s.async(s.req(http.MethodGet, "/assets/app.js", "Accept", fmt.Sprintf("text/a%d", i))))
			}
			id := s.key("/assets/app.js").ID()
			laWaitFor(t, "three waiters", func() bool { return flightWaitersOf(s.e, id) == 3 })
			release()
			check := func(rec *httptest.ResponseRecorder, i int) {
				t.Helper()
				wantNoAck(t, rec)
				wantCache(t, rec, "bypass")
				want := fmt.Sprintf("text/a%d", i)
				if rec.Body.String() != "for "+want || rec.Header().Get("Set-Cookie") != "for="+want {
					t.Fatalf("client %d got %q with Set-Cookie %q: another client's response", i, rec.Body.String(), rec.Header().Get("Set-Cookie"))
				}
			}
			check(<-leader, 0)
			for i, ch := range waiters {
				check(<-ch, i+1)
			}
			seen := s.rec.get()
			if seen.n != 4 {
				t.Fatalf("the home saw %d requests, want each client's own", seen.n)
			}
			got := map[string]bool{}
			for _, a := range seen.accepts {
				got[a] = true
			}
			for i := 0; i <= 3; i++ {
				if !got[fmt.Sprintf("text/a%d", i)] {
					t.Fatalf("the home never saw client %d's request: %q", i, seen.accepts)
				}
			}
			if st := s.store.Stats(); st.Entries != 0 {
				t.Fatalf("stored %+v", st)
			}
			wantReq := int64(1) // the acknowledged leader; the waiters' plain hops are the home's
			if mode == "unacknowledged" {
				wantReq = 0
			}
			if req, _, _ := s.row(); req != wantReq {
				t.Fatalf("metered %d requests at the far edge, want %d", req, wantReq)
			}
		})
	}
}

// ---- headers and trailers the client must not see -----------------------------

// The home's own Carlos-Cache is replaced, and the asset vocabulary never
// reaches a client as a trailer, announced or not, acknowledged or not.
func TestFarReservedTrailersNeverReachTheClient(t *testing.T) {
	reserved := []string{assetAckHeader, assetExpiresHeader, assetCacheHeader, assetFillHeader}
	for _, ack := range []bool{true, false} {
		for _, announced := range []bool{true, false} {
			t.Run(fmt.Sprintf("ack=%v/announced=%v", ack, announced), func(t *testing.T) {
				s := newFarScene(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/javascript")
					w.Header().Set("Cache-Control", "public, max-age=3600")
					w.Header().Set("Carlos-Cache", "hit")
					if announced {
						w.Header().Set("Trailer", strings.Join(append([]string{"X-Kept"}, reserved...), ", "))
					}
					io.WriteString(w, laBody)
					w.(http.Flusher).Flush()
					prefix := ""
					if !announced {
						prefix = http.TrailerPrefix
					}
					w.Header().Set(prefix+"X-Kept", "1")
					for _, h := range reserved {
						w.Header().Set(prefix+h, "forged")
					}
				})
				s.home.set(func(h *farHome) { h.ack = ack })
				front := httptest.NewServer(s.e)
				t.Cleanup(front.Close)
				req, err := http.NewRequest(http.MethodGet, front.URL+"/assets/app.js", nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Host = laHost
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if b, _ := io.ReadAll(resp.Body); string(b) != laBody {
					t.Fatalf("body = %q", b)
				}
				want := "bypass"
				if ack {
					want = "miss"
				}
				if got := resp.Header.Get("Carlos-Cache"); got != want {
					t.Fatalf("Carlos-Cache = %q, want this edge's %q", got, want)
				}
				for _, h := range reserved {
					if _, ok := resp.Trailer[http.CanonicalHeaderKey(h)]; ok {
						t.Errorf("the client received the %s trailer: %v", h, resp.Trailer)
					}
					for _, v := range resp.Header.Values("Trailer") {
						if strings.Contains(strings.ToLower(v), strings.ToLower(h)) {
							t.Errorf("the response announces the %s trailer: %q", h, v)
						}
					}
					if h != assetCacheHeader && resp.Header.Get(h) != "" {
						t.Errorf("the client received the %s header", h)
					}
				}
				if got := resp.Trailer.Get("X-Kept"); got != "1" {
					t.Errorf("X-Kept trailer = %q, want 1 (trailers %v)", got, resp.Trailer)
				}
			})
		}
	}
}

// ---- admission around the far catch (drift D8, D10) ---------------------------

// A far hit spends the owner's account throttle like any delivery (D8).
func TestFarHitsPassThePlanThrottle(t *testing.T) {
	s := newFarScene(t, assetOK(laBody))
	frozen := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	s.e.planLimiter = ratelimit.NewLimiter(func() time.Time { return frozen }, 1000)
	var on atomic.Bool
	s.e.SetPlanThrottleFor(func(rt registry.Route) (plans.Throttle, bool) {
		if !on.Load() || rt.Account != "abc" || rt.Kind != "instance" {
			return plans.Throttle{}, false
		}
		return plans.Throttle{Bandwidth: true, Until: frozen.Add(time.Hour)}, true
	})
	wantCache(t, s.get(t, "/assets/app.js"), "miss")
	s.meter.Drain()
	on.Store(true)
	refused := 0
	for i := 0; i <= plans.ThrottleRule.Burst; i++ {
		if rec := s.get(t, "/assets/app.js"); rec.Code == http.StatusTooManyRequests {
			refused++
		} else {
			wantCache(t, rec, "hit")
		}
	}
	if refused != 1 {
		t.Fatalf("%d far hits refused past the throttle's burst, want 1", refused)
	}
	row := s.meter.Drain().Rows[laHost]
	if row.PlanThrottled != 1 || row.Requests != int64(plans.ThrottleRule.Burst+1) {
		t.Fatalf("row = %+v, want one plan-throttle refusal and every answer metered", row)
	}
	if n := s.rec.get().n; n != 1 {
		t.Fatalf("the home saw %d requests, want 1", n)
	}
}

// A far fill holds a backhaul slot; a saturated hop is answered 503 with
// Retry-After: 2, with no dial (D10).
func TestFarFillHoldsABackhaulSlot(t *testing.T) {
	s := newFarScene(t, assetOK(laBody))
	old := backhaulMaxInflight.Load()
	backhaulMaxInflight.Store(0)
	t.Cleanup(func() { backhaulMaxInflight.Store(old) })
	rec := s.get(t, "/assets/app.js")
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "2" {
		t.Fatalf("saturated fill = %d Retry-After %q, want 503 and 2", rec.Code, rec.Header().Get("Retry-After"))
	}
	if n := s.rec.get().n; n != 0 {
		t.Fatalf("the home saw %d requests, want none", n)
	}
	backhaulMaxInflight.Store(old)
	wantCache(t, s.get(t, "/assets/app.js"), "miss")
	if v, ok := s.e.backhaulInflight.Load("betty"); !ok || v.(*atomic.Int64).Load() != 0 {
		t.Fatal("the fill's backhaul slot was not given back")
	}
}

// ---- review round 1 -------------------------------------------------------

// vocabApp answers like an app (or an old home) that sends the asset cache's
// vocabulary everywhere it can: a 103 carrying it beside a Link, then final
// headers and trailers (announced and not) carrying it, with an X-Kept
// trailer that must still flow.
func vocabApp(body string) http.HandlerFunc {
	reserved := []string{assetAckHeader, assetExpiresHeader, assetCacheHeader, assetFillHeader}
	return func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Link", "</assets/app.js>; rel=preload")
		for _, name := range reserved {
			h.Set(name, "forged-1xx")
		}
		w.WriteHeader(http.StatusEarlyHints)
		for _, name := range append([]string{"Link"}, reserved...) {
			h.Del(name)
		}
		h.Set("Content-Type", "application/javascript")
		h.Set("Cache-Control", "public, max-age=3600")
		h.Set("Trailer", strings.Join(append([]string{"X-Kept"}, reserved[:2]...), ", "))
		for _, name := range reserved {
			h.Set(name, "forged")
		}
		io.WriteString(w, body)
		w.(http.Flusher).Flush()
		h.Set("X-Kept", "1")
		h.Set(assetAckHeader, "forged-trailer")
		h.Set(assetExpiresHeader, "4102444800")
		h.Set(http.TrailerPrefix+assetCacheHeader, "forged-trailer")
		h.Set(http.TrailerPrefix+assetFillHeader, "forged-trailer")
	}
}

// Every backhauled response reaches its client without the asset
// vocabulary, in a 1xx, a final header or a trailer, whether the far edge
// caught the request or not: an older home box strips nothing.
func TestBackhaulScrubsTheAssetVocabulary(t *testing.T) {
	reserved := []string{assetAckHeader, assetExpiresHeader, assetCacheHeader, assetFillHeader}
	for _, tc := range []struct {
		name, path string
		unarmed    bool
		noAck      bool
		cache      string // the Carlos-Cache this edge itself answers, "" for none
		fill       bool   // a fill, which forwards no 1xx at all (Task 5)
	}{
		{name: "uncaught path", path: "/index.html"},
		{name: "unarmed edge", path: "/assets/app.js", unarmed: true},
		{name: "caught non-canonical fallback", path: "/assets//app.js", cache: "bypass"},
		{name: "caught unacknowledged fill", path: "/assets/app.js", noAck: true, cache: "bypass", fill: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newFarScene(t, vocabApp(laBody))
			if tc.unarmed {
				s.e.assets.Store(nil)
			}
			s.home.set(func(h *farHome) { h.ack = !tc.noAck })
			front := httptest.NewServer(s.e)
			t.Cleanup(front.Close)
			req, err := http.NewRequest(http.MethodGet, front.URL+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = laHost
			var mu sync.Mutex
			var early []http.Header
			req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
				Got1xxResponse: func(code int, h textproto.MIMEHeader) error {
					mu.Lock()
					early = append(early, http.Header(h).Clone())
					mu.Unlock()
					return nil
				},
			}))
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if b, _ := io.ReadAll(resp.Body); string(b) != laBody {
				t.Fatalf("body = %q", b)
			}
			mu.Lock()
			defer mu.Unlock()
			switch {
			case tc.fill && len(early) != 0:
				t.Fatalf("1xx responses %v, want none from a fill", early)
			case !tc.fill && (len(early) != 1 || early[0].Get("Link") == ""):
				t.Fatalf("1xx responses %v, want the home's 103 with its Link", early)
			}
			for _, name := range reserved {
				for _, h := range early {
					if v := h.Values(name); len(v) > 0 {
						t.Errorf("the 103 carried %s %q", name, v)
					}
				}
				if name == assetCacheHeader {
					if got := resp.Header.Get(name); got != tc.cache {
						t.Errorf("Carlos-Cache = %q, want %q", got, tc.cache)
					}
				} else if v := resp.Header.Values(name); len(v) > 0 {
					t.Errorf("the response carried %s %q", name, v)
				}
				if _, ok := resp.Trailer[http.CanonicalHeaderKey(name)]; ok {
					t.Errorf("the client received the %s trailer: %v", name, resp.Trailer)
				}
				for _, v := range resp.Header.Values("Trailer") {
					if strings.Contains(strings.ToLower(v), strings.ToLower(name)) {
						t.Errorf("the response announces the %s trailer: %q", name, v)
					}
				}
			}
			if got := resp.Trailer.Get("X-Kept"); got != "1" {
				t.Errorf("X-Kept trailer = %q, want 1 (trailers %v)", got, resp.Trailer)
			}
		})
	}
}

// The fair-share refusal of a far fill is the backhaul's own 429, with no
// dial, and the flight is settled so nobody waits on it (D10).
func TestFarFillShedByTheFairShareIs429(t *testing.T) {
	t.Setenv("CARLOS_RATE_LIMIT", "off")
	t.Setenv("CARLOS_BACKHAUL_FAIR_SHARE", "enforce")
	s := newFarScene(t, assetOK(laBody))
	backhaulCap(t, 64) // 32 held is half full
	req := s.req(http.MethodGet, "/assets/app.js")
	key := s.e.backhaulVisitor(req).key
	if key == "" {
		t.Fatal("precondition: the request must have a fair-share key")
	}
	for i := 0; i < 32; i++ {
		release, ok, shed := s.e.backhaulAcquire("betty", keyed(key))
		if !ok || shed {
			t.Fatalf("holding slot %d: ok=%v shed=%v", i+1, ok, shed)
		}
		t.Cleanup(release)
	}
	rec := s.serve(req)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" || rec.Body.String() != rateLimitBody {
		t.Fatalf("shed fill = %d Retry-After %q %q, want the backhaul's 429", rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
	}
	if n := s.rec.get().n; n != 0 {
		t.Fatalf("the home saw %d requests, want none", n)
	}
	if n := flightWaitersOf(s.e, s.key("/assets/app.js").ID()); n != 0 || len(s.e.assets.Load().flight.m) != 0 {
		t.Fatalf("the refused fill left its flight open (%d waiters, %d flights)", n, len(s.e.assets.Load().flight.m))
	}
	if got := s.e.BackhaulSheds().ByBox["betty"].Requests.FairShare; got != 1 {
		t.Fatalf("far fill share refusals = %d, want 1", got)
	}
	if v, _ := s.e.backhaulInflight.Load("betty"); v.(*atomic.Int64).Load() != 32 {
		t.Fatalf("box count = %d, want the 32 held", v.(*atomic.Int64).Load())
	}
}

// A buffered initiator whose acknowledged fill fails after the headers (a
// Set-Cookie trailer vetoes it) is re-forwarded as a plain hop. That one
// delivery is billed once, by the home that served it, for the bytes
// delivered; the far edge bills nothing and the acknowledged fill nothing.
func TestFarBufferedReforwardIsBilledOnce(t *testing.T) {
	var home *laScene
	homeMeter := NewUsageMeter()
	s := newFarEdge(t, func(key []byte, m *homeMap) http.Handler {
		home = newLAScene(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/javascript")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			w.Header().Set("Trailer", "Set-Cookie")
			io.WriteString(w, laBody)
			w.(http.Flusher).Flush()
			w.Header().Set("Set-Cookie", "late=1")
		})
		hm := newHomeMap(m.s, "betty")
		refreshHomeMap(t, hm)
		home.e.homes.Store(hm)
		home.e.EnableUsage(homeMeter)
		return home.e
	})
	rec := s.get(t, "/assets/app.js", "Range", "bytes=0-6")
	wantCache(t, rec, "bypass")
	if rec.Code != 200 || rec.Body.String() != laBody {
		t.Fatalf("re-forwarded = %d %q, want the app's whole answer", rec.Code, rec.Body.String())
	}
	if n := home.b.n.Load(); n != 3 {
		t.Fatalf("the app saw %d requests, want 3 (the far fill, the home's own fill, its fallback)", n)
	}
	if st := s.store.Stats(); st.Entries != 0 {
		t.Fatalf("the far edge stored a vetoed fill: %+v", st)
	}
	if req, _, ok := s.row(); ok && req != 0 {
		t.Fatalf("the far edge billed %d request(s), want none: the home billed the delivery", req)
	}
	row := homeMeter.Drain().Rows[laHost]
	if row.Requests != 1 || row.BytesOut != int64(rec.Body.Len()) || row.HopRequests != 1 {
		t.Fatalf("home row = %+v, want one hop of %d delivered bytes", row, rec.Body.Len())
	}
}

// A caught request forwarded uncached on a box holding the route
// (assetForward) gets the same 1xx scrub as a backhaul: the app's 103 keeps
// its Link and loses the asset vocabulary.
func TestLocalFallbackScrubsInformationalVocabulary(t *testing.T) {
	s := newLAScene(t, vocabApp(laBody))
	front := httptest.NewServer(s.e)
	t.Cleanup(front.Close)
	req, err := http.NewRequest(http.MethodGet, front.URL+"/assets//app.js", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = laHost
	var mu sync.Mutex
	var early []http.Header
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		Got1xxResponse: func(code int, h textproto.MIMEHeader) error {
			mu.Lock()
			early = append(early, http.Header(h).Clone())
			mu.Unlock()
			return nil
		},
	}))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if got := resp.Header.Get(assetCacheHeader); got != "bypass" {
		t.Fatalf("Carlos-Cache = %q, want bypass", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(early) != 1 || early[0].Get("Link") == "" {
		t.Fatalf("1xx responses %v, want the app's 103 with its Link", early)
	}
	for _, name := range []string{assetAckHeader, assetExpiresHeader, assetCacheHeader, assetFillHeader} {
		if v := early[0].Values(name); len(v) > 0 {
			t.Errorf("the 103 carried %s %q", name, v)
		}
	}
}

// ---- protection on the far catch (final review F1) ------------------------

// Far deliveries meet the hard and probe checks as a request the home serves
// does. Assets under a hard-tier path (.env) and a probe-tier path (.php) are
// warmed while protection watches, and a far hit of each is recorded as a
// watch. Then protection blocks, with the same disk store: every far hit is
// answered with the block page, recorded as a block and billed like one, and
// a cold path is refused before any fill, on both forwarding branches. The
// home is not asked for any of it.
func TestFarHitsMeetTheGuard(t *testing.T) {
	rules := map[string]struct {
		id   string
		tier reqrec.Tier
	}{
		"/assets/.env":    {"hard.secrets.env", reqrec.TierHard},
		"/assets/app.php": {"probe.php.php", reqrec.TierProbe},
	}
	for _, branch := range []struct {
		name   string
		locals []string
	}{
		{"lookup miss", nil},
		{"exact remote", []string{"*.example.com"}},
	} {
		t.Run(branch.name, func(t *testing.T) {
			s := newFarScene(t, assetOK(laBody), branch.locals...)
			rec := &memRecorder{}
			s.e.EnableRequestRecords(rec)
			s.e.guard = guardWatch
			for p := range rules {
				wantCache(t, s.get(t, p), "miss")
			}
			// A fill reached the home as a hop, and the home records it.
			if len(rec.match) != 0 || len(rec.resp) != 0 {
				t.Fatalf("the far edge recorded fills: matches %+v responses %+v", rec.match, rec.resp)
			}
			s.meter.Drain()

			for p, want := range rules {
				before := len(rec.match)
				hit := s.get(t, p)
				wantCache(t, hit, "hit")
				if hit.Code != 200 || hit.Body.String() != laBody {
					t.Fatalf("watched far hit of %s = %d %q", p, hit.Code, hit.Body.String())
				}
				if len(rec.match) != before+1 {
					t.Fatalf("watched far hit of %s: %d matches recorded, want one", p, len(rec.match)-before)
				}
				m := rec.match[len(rec.match)-1]
				if m.Kind != reqrec.KindWatch || m.RuleID != want.id || m.Tier != want.tier || m.Status != 200 ||
					m.Acct != "abc" || m.App != "shop" || m.Host != laHost || m.Path != p || m.Ref != "" {
					t.Fatalf("watched far hit of %s recorded %+v", p, m)
				}
			}

			s.e.guard = guardBlock
			calls := s.rec.get().n
			cold := "/assets/cold.php"
			for _, p := range []string{"/assets/.env", "/assets/app.php", cold} {
				before := len(rec.match)
				got := s.get(t, p)
				code := got.Header().Get("X-Carlos-Ref")
				if got.Code != http.StatusNotFound || code == "" || got.Header().Get("Carlos-Cache") != "" || strings.Contains(got.Body.String(), laBody) {
					t.Fatalf("blocked far request for %s = %d ref %q Carlos-Cache %q body %q, want the block page",
						p, got.Code, code, got.Header().Get("Carlos-Cache"), got.Body.String())
				}
				if len(rec.match) != before+1 {
					t.Fatalf("blocked far request for %s: %d matches recorded, want one", p, len(rec.match)-before)
				}
				if m := rec.match[len(rec.match)-1]; m.Kind != reqrec.KindBlock || m.Ref != code || m.Status != 404 || m.Acct != "abc" {
					t.Fatalf("blocked far request for %s recorded %+v", p, m)
				}
			}
			if n := s.rec.get().n; n != calls {
				t.Fatalf("the home saw %d request(s) while the far edge blocked", n-calls)
			}
			if _, ok := s.store.Get(s.key(cold)); ok {
				t.Fatal("a blocked cold path was filled")
			}
			for p := range rules {
				if _, ok := s.store.Get(s.key(p)); !ok {
					t.Fatalf("the warm entry for %s went", p)
				}
			}
			if row := s.meter.Drain().Rows[laHost]; row.Requests != int64(len(rules)+3) {
				t.Fatalf("row = %+v, want the %d watched hits and the 3 block pages metered", row, len(rules))
			}
			if len(rec.resp) != 0 {
				t.Fatalf("plain responses recorded %+v, want matches only", rec.resp)
			}
		})
	}
}

// ---- preconditions on a cold far request (final review F5) ---------------

// A cold far request carrying a failing If-Match or If-Unmodified-Since is
// answered as its warm repeat is: 412 from the entry the fill stored. The
// fill hop carries neither header.
func TestFarColdMissAnswersFailingPreconditionsFromTheEntry(t *testing.T) {
	for name, h := range assetPreconditions {
		t.Run(name, func(t *testing.T) {
			s := newFarScene(t, assetValidated())
			cold := s.get(t, "/assets/app.js", h[0], h[1])
			wantCache(t, cold, "miss")
			if got := s.rec.get().header.Get(h[0]); got != "" {
				t.Fatalf("the fill hop carried %s %q", h[0], got)
			}
			warm := s.get(t, "/assets/app.js", h[0], h[1])
			wantCache(t, warm, "hit")
			if cold.Code != http.StatusPreconditionFailed || warm.Code != cold.Code || cold.Body.Len() != 0 {
				t.Fatalf("cold %d (%d body bytes), warm %d; want 412 for both", cold.Code, cold.Body.Len(), warm.Code)
			}
			if n := s.rec.get().n; n != 1 {
				t.Fatalf("the home saw %d requests, want 1", n)
			}
		})
	}
}

// An uncaught local request (outside every asset prefix, so neither catch
// sees it) proxied to an app that sends the asset vocabulary on a 103: the
// 103 reaches the client with its Link and without the vocabulary, on the
// cacheable GET path and on the plain proxy path alike (final review F6).
func TestUncaughtLocalInformationalVocabularyIsScrubbed(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			s := newLAScene(t, vocabApp(laBody))
			front := httptest.NewServer(s.e)
			t.Cleanup(front.Close)
			req, err := http.NewRequest(method, front.URL+"/index.html", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = laHost
			var mu sync.Mutex
			var early []http.Header
			req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
				Got1xxResponse: func(code int, h textproto.MIMEHeader) error {
					mu.Lock()
					early = append(early, http.Header(h).Clone())
					mu.Unlock()
					return nil
				},
			}))
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if b, _ := io.ReadAll(resp.Body); string(b) != laBody {
				t.Fatalf("body = %q", b)
			}
			if got := resp.Header.Get(assetCacheHeader); got != "" {
				t.Fatalf("an uncaught response carried Carlos-Cache %q", got)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(early) != 1 || early[0].Get("Link") == "" {
				t.Fatalf("1xx responses %v, want the app's 103 with its Link", early)
			}
			for _, name := range []string{assetAckHeader, assetExpiresHeader, assetCacheHeader, assetFillHeader} {
				if v := early[0].Values(name); len(v) > 0 {
					t.Errorf("the 103 carried %s %q", name, v)
				}
			}
		})
	}
}

// ---- answers the far edge writes itself are recorded (fix wave 5) ---------

// With protection watching, a far request a rule matches (/assets/.env) is
// recorded by the far edge exactly once, with the status the client got,
// whenever the far edge answers it itself: a backhaul refusal written before
// any hop reaches the home (saturation's 503, the fair share's 429), and a
// waiter's hit from the leader's fill. A fill that reached the home is the
// home's to record (ordinary-backhaul parity), so the leader adds nothing.
func TestFarLocalAnswersAreRecorded(t *testing.T) {
	const p = "/assets/.env"
	watched := func(t *testing.T, s *farScene) *memRecorder {
		t.Helper()
		rec := &memRecorder{}
		s.e.EnableRequestRecords(rec)
		s.e.guard = guardWatch
		return rec
	}
	wantOne := func(t *testing.T, rec *memRecorder, status int) {
		t.Helper()
		if len(rec.resp) != 0 || len(rec.match) != 1 {
			t.Fatalf("recorded %d responses and %d matches, want one match", len(rec.resp), len(rec.match))
		}
		if m := rec.match[0]; m.Kind != reqrec.KindWatch || m.RuleID != "hard.secrets.env" || m.Status != status || m.Path != p || m.Acct != "abc" {
			t.Fatalf("recorded %+v, want a watch match with status %d", m, status)
		}
	}
	t.Run("saturated backhaul", func(t *testing.T) {
		s := newFarScene(t, assetOK(laBody))
		rec := watched(t, s)
		old := backhaulMaxInflight.Load()
		backhaulMaxInflight.Store(0)
		t.Cleanup(func() { backhaulMaxInflight.Store(old) })
		got := s.get(t, p)
		if got.Code != http.StatusServiceUnavailable {
			t.Fatalf("saturated fill = %d, want 503", got.Code)
		}
		if n := s.rec.get().n; n != 0 {
			t.Fatalf("the home saw %d requests, want none", n)
		}
		wantOne(t, rec, http.StatusServiceUnavailable)
	})
	t.Run("fair share", func(t *testing.T) {
		s := newFarScene(t, assetOK(laBody))
		rec := watched(t, s)
		s.e.rateMode = RateEnforce
		backhaulCap(t, 64) // 32 held is half full
		req := s.req(http.MethodGet, p)
		key := s.e.backhaulVisitor(req).key
		for i := 0; i < 32; i++ {
			release, ok, shed := s.e.backhaulAcquire("betty", keyed(key))
			if !ok || shed {
				t.Fatalf("holding slot %d: ok=%v shed=%v", i+1, ok, shed)
			}
			t.Cleanup(release)
		}
		if got := s.serve(req); got.Code != http.StatusTooManyRequests {
			t.Fatalf("shed fill = %d, want 429", got.Code)
		}
		if n := s.rec.get().n; n != 0 {
			t.Fatalf("the home saw %d requests, want none", n)
		}
		wantOne(t, rec, http.StatusTooManyRequests)
	})
	t.Run("waiter hit", func(t *testing.T) {
		first, started, hold, release := fillGate()
		s := newFarScene(t, func(w http.ResponseWriter, r *http.Request) {
			if first() {
				close(started)
				hold()
			}
			assetOK(laBody)(w, r)
		})
		t.Cleanup(release)
		rec := &lockedRecorder{}
		s.e.EnableRequestRecords(rec)
		s.e.guard = guardWatch
		leader := s.async(s.req(http.MethodGet, p))
		<-started
		waiter := s.async(s.req(http.MethodGet, p))
		laWaitFor(t, "the waiter", func() bool { return flightWaitersOf(s.e, s.key(p).ID()) == 1 })
		release()
		wantCache(t, <-leader, "miss")
		wantCache(t, <-waiter, "hit")
		ms := rec.matches()
		if len(ms) != 1 || ms[0].Kind != reqrec.KindWatch || ms[0].Status != http.StatusOK || ms[0].Path != p {
			t.Fatalf("recorded %+v, want the waiter's hit only", ms)
		}
	})
}

// ---- per-instance attribution (instance usage T11) -------------------------

// publishBlock lands betty's edges file homing host alone, owned by abc/shop,
// with primary as its asset block's primary ("" leaves the field out, as an
// older publisher does).
func (s *farScene) publishBlock(t *testing.T, at time.Time, host, primary string) {
	t.Helper()
	putJSON(t, s.m.s, "control/edges/betty.json", fmt.Sprintf(
		`{"v":1,"box":"betty","eip":%q,"hosts":{%q:{"role":"home","account":"abc","app":"shop",`+
			`"assets":{"paths":["/assets/"],"gen":%q,"at":%d,"primary":%q}}}}`,
		s.eip, host, laGen, at.Unix(), primary))
	refreshHomeMap(t, s.m)
}

// farInstanceCase serves a miss then a hit for host through the far catch
// and returns the drain.
func farInstanceCase(t *testing.T, host, primary string) usage.EdgeFlush {
	t.Helper()
	s := newFarScene(t, assetOK(laBody))
	s.publishBlock(t, time.Now(), host, primary)
	s.meter.SetClock(func() time.Time { return time.Unix(1_796_000_000, 0) })
	for _, want := range []string{"miss", "hit"} {
		rec := s.serve(httptest.NewRequest(http.MethodGet, "http://"+host+"/assets/app.js", nil))
		wantNoAck(t, rec)
		wantCache(t, rec, want)
		if rec.Code != 200 || rec.Body.String() != laBody {
			t.Fatalf("%s = %d %q", want, rec.Code, rec.Body.String())
		}
	}
	f := s.meter.Drain()
	if row := f.Rows[host]; row.Requests != 2 || row.BytesOut != int64(2*len(laBody)) || row.Account != "abc" || row.App != "shop" {
		t.Fatalf("old row %s = %+v, want 2 requests of %d bytes for abc/shop", host, row, len(laBody))
	}
	return f
}

// wantFarInstance: the drain holds one bucket, abc/shop's, under instance.
func wantFarInstance(t *testing.T, f usage.EdgeFlush, instance string) {
	t.Helper()
	want := map[usage.InstanceBucket]usage.InstanceCount{
		{Hour: 1_796_000_000 / 3600, Account: "abc", App: "shop", Instance: instance}: {Requests: 2, BytesOut: int64(2 * len(laBody))},
	}
	if !maps.Equal(f.Instances, want) {
		t.Fatalf("instances = %+v, want %+v", f.Instances, want)
	}
}

// A far delivery of the primary's own name is the primary's.
func TestFarAssetInstanceIsThePrimary(t *testing.T) {
	wantFarInstance(t, farInstanceCase(t, laHost, laHost), laHost)
}

// A far delivery under an alias keeps the request host in the old rows and is
// unattributable in the new family: the block's primary may be an hour old.
func TestFarAssetAliasIsUnattributed(t *testing.T) {
	// Under example.com: the fake home's test certificate covers only that.
	const alias = "www.example.com"
	wantFarInstance(t, farInstanceCase(t, alias, laHost), "")
}

// A block from an older publisher names no primary: unattributable.
func TestFarAssetNoPrimaryIsUnattributed(t *testing.T) {
	wantFarInstance(t, farInstanceCase(t, laHost, ""), "")
}
