package edge

// Region HA P1b-2 Task 2: the front-door forward. The scene is the
// multi-region backhaul's (newBackhaulSceneWith): two real Edges over one
// DirStore, real TLS on both doors, the mesh key minted into the bucket and
// real hop auth. Here both boxes serve the same born-HA hosts, both are in
// region "ie" and placement "p" with the same data bucket and secrets key,
// and annie's activator is a fake HAForwarder naming betty as the holder.
// Every request below is a real client's, handshaken with annie by name.
//
// One seam stands in for the network: every box in a scene is dialled on
// one port (backhaulPort), so forwardDial sends annie's forwards to betty's
// door, where the dial address would be betty's EIP in production.

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/analytics"
	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/reqrec"
	"github.com/carlosframework/platform/internal/usage"
)

const (
	// fwHost is the plain born-HA instance both boxes serve.
	fwHost = "ha.forward.test"
	// fwGatedHost is the same behind the password gate.
	fwGatedHost = "gated.forward.test"
	// fwAssetHost is an ungated HA instance whose /assets/ the asset cache
	// catches on both boxes.
	fwAssetHost = "assets.forward.test"
	// fwRateHost is an HA instance with a one-request backstop.
	fwRateHost = "rate.forward.test"
	// fwLegacyHost is an activator-managed instance that is not HA.
	fwLegacyHost = "legacy.forward.test"

	fwAssetBody = "console.log('forwarded');\n"
	fwPassword  = "correct horse"
)

// fwBigBody is a page large and repetitive enough for the edge to gzip.
var fwBigBody = strings.Repeat("<p>forwarded and compressible</p>\n", 2048)

var fwHosts = []string{fwHost, fwGatedHost, fwAssetHost, fwRateHost, fwLegacyHost}

// fwAct is a box's activator: it wakes nothing (the route's TCP upstream
// answers) and, as an HAForwarder, names target (or refuses, when refuse is
// set) and keeps every note.
type fwAct struct {
	target      string
	kind        ForwardKind
	unavailable bool
	refuse      bool
	gen         uint64
	asked       atomic.Int64
	mu          sync.Mutex
	notes       []fwNote
	// noteC, when set, is sent every note once it is recorded, so a test
	// can wait for one instead of sleeping. Give it room for every note.
	noteC chan fwNote
}

type fwNote struct {
	host string
	res  ForwardResult
}

var _ HAForwarder = (*fwAct)(nil)

func (a *fwAct) ServeHTTP(w http.ResponseWriter, r *http.Request, _ registry.Route, _ http.Handler) bool {
	// The platform's own refusal of a forwarded request (Task 3's answer):
	// written by the activator, never by the app.
	if r.URL.Path == "/platform-held" {
		w.Header().Set(holderHeader, r.URL.Query().Get("ref"))
		w.Header().Set("Retry-After", "1")
		MarkAnswered(r)
		http.Error(w, "instance is waking elsewhere; retry shortly", http.StatusServiceUnavailable)
		return true
	}
	return false
}
func (a *fwAct) RetireExcept(map[string]bool) {}
func (a *fwAct) AdmitHeldLeg(context.Context, registry.Route) (HeldLeg, error) {
	return nil, errors.New("asleep")
}
func (a *fwAct) HeldAdmissible(string) bool   { return false }
func (a *fwAct) SetHeldWakeHook(func(string)) {}
func (a *fwAct) ForwardTarget(_ context.Context, _ registry.Route, _ func() boxchoice.WakeSnapshot) ForwardDecision {
	a.asked.Add(1)
	return ForwardDecision{Ref: a.target, Refuse: a.refuse, Gen: a.gen, Kind: a.kind, Unavailable: a.unavailable}
}

func (a *fwAct) NoteForward(host string, res ForwardResult) {
	n := fwNote{host, res}
	a.mu.Lock()
	a.notes = append(a.notes, n)
	a.mu.Unlock()
	if a.noteC != nil {
		a.noteC <- n
	}
}

// nextNote waits for the next note on noteC.
func (a *fwAct) nextNote(t *testing.T) fwNote {
	t.Helper()
	select {
	case n := <-a.noteC:
		return n
	case <-time.After(10 * time.Second):
		t.Fatalf("no note within 10 s; noted %+v", a.noted())
		return fwNote{}
	}
}

func (a *fwAct) noted() []fwNote {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]fwNote(nil), a.notes...)
}

// fwPlainAct is an activator without the forwarding interface.
type fwPlainAct struct{}

func (fwPlainAct) ServeHTTP(http.ResponseWriter, *http.Request, registry.Route, http.Handler) bool {
	return false
}
func (fwPlainAct) RetireExcept(map[string]bool) {}
func (fwPlainAct) AdmitHeldLeg(context.Context, registry.Route) (HeldLeg, error) {
	return nil, errors.New("asleep")
}
func (fwPlainAct) HeldAdmissible(string) bool   { return false }
func (fwPlainAct) SetHeldWakeHook(func(string)) {}

// fwApp is one box's app behind every forward host. Its ordinary body names
// the box, the host and the path; /missing is a 404; /holder answers 503 with
// X-Carlos-Holder set to its ref query (none when the query is empty), or
// the status query's status; /big is a large compressible page;
// /assets/ is a cacheable script, and /assets/held.js waits on the first
// request until the test releases it; an upgrade echoes with the box's name.
type fwAppServer struct {
	srv                         *httptest.Server
	n                           atomic.Int64
	first                       func() bool
	started                     chan struct{}
	wait, release               func()
	heldRequests, assetRequests atomic.Int64
	// creds counts the requests that reached the app with a Cookie or an
	// Authorization header.
	creds atomic.Int64
}

func fwApp(t *testing.T, box string) *fwAppServer {
	t.Helper()
	a := &fwAppServer{}
	a.first, a.started, a.wait, a.release = fillGate()
	t.Cleanup(a.release)
	echo := upgradeEchoHandler(box)
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.n.Add(1)
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			a.creds.Add(1)
		}
		switch {
		case isUpgradeRequest(r):
			echo.ServeHTTP(w, r)
		case r.URL.Path == "/missing":
			http.NotFound(w, r)
		case r.URL.Path == "/echo-body":
			// The body as delivered: its length and a digest, so a replay
			// can be checked byte for byte (replay_test.go).
			b, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			sum := sha256.Sum256(b)
			fmt.Fprintf(w, "%s|%d|%x", box, len(b), sum[:8])
		case r.URL.Path == "/echo-replayable":
			// What the app was handed of the replay mark, and an app's
			// attempt at the platform's handover answer (handover.go).
			w.Header().Set(HandoverHeader, "holder=app; gen=1")
			fmt.Fprintf(w, "%s|replayable=%q", box, r.Header.Get(ReplayableHeader))
		case r.URL.Path == "/holder":
			if ref := r.URL.Query().Get("ref"); ref != "" {
				w.Header().Set(holderHeader, ref)
			}
			status := http.StatusServiceUnavailable
			if r.URL.Query().Get("status") == "200" {
				status = http.StatusOK
			}
			w.Header().Set("Retry-After", "1")
			http.Error(w, "held", status)
		case r.URL.Path == "/trailer-holder":
			// X-Carlos-Holder after the body, beside an ordinary trailer:
			// announced in a Trailer header, or not (TrailerPrefix).
			announced := r.URL.Query().Get("announced") == "1"
			if announced {
				w.Header().Set("Trailer", "X-Kept, "+holderHeader)
			}
			io.WriteString(w, "trailed")
			w.(http.Flusher).Flush()
			prefix := ""
			if !announced {
				prefix = http.TrailerPrefix
			}
			w.Header().Set(prefix+"X-Kept", "1")
			w.Header().Set(prefix+holderHeader, "carol")
		case r.URL.Path == "/big":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, fwBigBody)
		case r.URL.Path == "/assets/held.js":
			a.heldRequests.Add(1)
			if a.first() {
				close(a.started)
				a.wait()
			}
			assetOK(fwAssetBody, "ETag", `"f1"`)(w, r)
		case strings.HasPrefix(r.URL.Path, "/assets/"):
			a.assetRequests.Add(1)
			assetOK(fwAssetBody, "ETag", `"f1"`)(w, r)
		default:
			fmt.Fprintf(w, "%s|%s|%s", box, r.Host, r.URL.Path)
		}
	}))
	t.Cleanup(a.srv.Close)
	return a
}

// fwScene is the armed two-edge scene: annie forwards, betty holds.
type fwScene struct {
	*backhaulScene
	aAct, bAct     *fwAct
	aApp, bApp     *fwAppServer
	aMeter, bMeter *UsageMeter
	aObs, bObs     *memAnalytics
	aRec, bRec     *lockedRecorder
	aStore, bStore *assetcache.Store
	hash           string
	// seen are the record and observation counts the last take returned up to.
	seen map[*lockedRecorder][2]int
	obs  map[*memAnalytics]int
}

type fwOpts struct {
	// aAct replaces annie's forwarding fake (nil keeps it).
	aAct Activator
	// bAct replaces betty's (nil keeps it).
	bAct Activator
	// aTarget is the box annie's fake names ("" is betty).
	aTarget string
	// bettyLacks leaves betty without the HA hosts: in view, not serving.
	bettyLacks bool
	// certs are more names both boxes hold certificates for.
	certs []string
}

func newFwScene(t *testing.T, o fwOpts) *fwScene {
	t.Helper()
	t.Setenv("CARLOS_RATE_LIMIT", "observe")
	t.Setenv("CARLOS_REGION_HA", "")
	hash, err := gate.Hash(fwPassword)
	if err != nil {
		t.Fatal(err)
	}
	x := &fwScene{
		aAct: &fwAct{target: "betty"}, bAct: &fwAct{target: "annie"},
		aApp: fwApp(t, "annie"), bApp: fwApp(t, "betty"),
		aMeter: NewUsageMeter(), bMeter: NewUsageMeter(),
		aObs: &memAnalytics{}, bObs: &memAnalytics{},
		aRec: &lockedRecorder{}, bRec: &lockedRecorder{},
		hash: hash, seen: map[*lockedRecorder][2]int{}, obs: map[*memAnalytics]int{},
	}
	routes := func(addr string) []registry.Route {
		base := registry.Route{Kind: "instance", Hibernate: true, Addr: addr, Status: "ready", Account: "abc", App: "shop"}
		rs := make([]registry.Route, 0, len(fwHosts))
		for _, h := range fwHosts {
			rt := base
			rt.Host = h
			switch h {
			case fwGatedHost:
				rt.Gate = hash
			case fwAssetHost:
				rt.AssetGen, rt.Version = laGen, laBuild
			case fwRateHost:
				rt.RateLimit = `{"rate":1,"burst":1}`
			}
			rs = append(rs, rt)
		}
		return rs
	}
	if o.aTarget != "" {
		x.aAct.target = o.aTarget
	}
	var aAct, bAct Activator = x.aAct, x.bAct
	if o.aAct != nil {
		aAct = o.aAct
	}
	if o.bAct != nil {
		bAct = o.bAct
	}
	extra := backhaulSceneExtra{
		homeRoutes: routes(x.aApp.srv.Listener.Addr().String()),
		homeAct:    aAct,
		farAct:     bAct,
		certs:      append(append([]string(nil), fwHosts...), o.certs...),
	}
	if !o.bettyLacks {
		extra.farRoutes = routes(x.bApp.srv.Listener.Addr().String())
	}
	x.backhaulScene = newBackhaulSceneWith(t, extra)
	for _, be := range []*backhaulEdge{x.a, x.b} {
		for _, h := range fwHosts {
			if h == fwLegacyHost {
				continue
			}
			if _, ok := be.edge.lookupUpstream(h); !ok {
				continue
			}
			if err := be.reg.SetHA(h); err != nil {
				t.Fatalf("SetHA %s: %v", h, err)
			}
		}
		if err := be.edge.Reload(); err != nil {
			t.Fatal(err)
		}
	}
	x.publishViewFiles(t, time.Now())
	x.converge(t)
	fwDialTo(t, x.b.tlsAddr)

	x.aStore = openStoreAt(t, filepath.Join(t.TempDir(), "asset-cache"))
	x.bStore = openStoreAt(t, filepath.Join(t.TempDir(), "asset-cache"))
	for _, w := range []struct {
		be    *backhaulEdge
		meter *UsageMeter
		obs   *memAnalytics
		rec   *lockedRecorder
		store *assetcache.Store
	}{{x.a, x.aMeter, x.aObs, x.aRec, x.aStore}, {x.b, x.bMeter, x.bObs, x.bRec, x.bStore}} {
		e := w.be.edge
		e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
		e.EnableUsage(w.meter)
		e.EnableAnalytics(w.obs)
		e.SetAnalyticsOn(map[string]bool{"abc/shop": true})
		e.EnableRequestRecords(w.rec)
		e.guard = guardWatch
		armForTest(t, e, w.store, &fakeLocalAssets{
			hosts: map[string]HostAssets{fwAssetHost: {Account: "abc", App: "shop", Paths: []string{"/assets/"},
				Gen: laGen, At: time.Now(), Primary: fwAssetHost}},
			builds: map[string]bool{laBuild: true},
		})
	}
	return x
}

// publishViewFiles rewrites both boxes' edges files with the holder view's
// fields: one region and placement, one data bucket and secrets key, written
// at gen.
func (x *fwScene) publishViewFiles(t *testing.T, gen time.Time) {
	t.Helper()
	for _, f := range []struct {
		box, eip string
		hosts    []string
	}{{"annie", x.aEIP, []string{e2eHomedHost, e2eMovedHost}}, {"betty", x.bEIP, []string{e2eSenderHost}}} {
		parts := make([]string, 0, len(f.hosts))
		for _, h := range f.hosts {
			parts = append(parts, fmt.Sprintf(`%q:{"role":"home"}`, h))
		}
		putJSON(t, x.seed, "control/edges/"+f.box+".json", fmt.Sprintf(
			`{"v":1,"box":%q,"eip":%q,"region":"ie","placement":"p","generation":%q,"data_bucket":"bkt","secrets_key_fp":"fp","hosts":{%s}}`,
			f.box, f.eip, gen.UTC().Format(time.RFC3339), strings.Join(parts, ",")))
	}
}

// fwDialTo points every forward dial at addr for the test's lifetime.
func fwDialTo(t *testing.T, addr string) {
	t.Helper()
	old := forwardDial
	forwardDial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	t.Cleanup(func() { forwardDial = old })
}

func (x *fwScene) fetch(t *testing.T, host, path string, hdr ...string) (*http.Response, string) {
	t.Helper()
	return x.do(t, http.MethodGet, host, path, hdr...)
}

// do is fetch with the method given, through annie's client.
func (x *fwScene) do(t *testing.T, method, host, path string, hdr ...string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, "https://"+host+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range e2eHeaders(hdr) {
		req.Header.Set(k, v)
	}
	resp, err := x.a.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s%s: %v", method, host, path, err)
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(b)
}

func (x *fwScene) fetchAsync(host, path string) <-chan e2eResult {
	ch := make(chan e2eResult, 1)
	go func() {
		resp, err := x.try(x.a, "https://"+host+path, e2eHeaders(nil), true)
		if err != nil {
			ch <- e2eResult{err: err}
			return
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		ch <- e2eResult{resp: resp, body: string(b), err: err}
	}()
	return ch
}

// fwBox is what one box recorded for a host since the last take.
type fwBox struct {
	use   usage.EdgeRow
	obs   []analytics.Obs
	resp  []reqrec.Response
	match []reqrec.Match
}

// take waits for every handler on both boxes to return, then drains both
// meters for host and returns each box's new observations and records.
func (x *fwScene) take(t *testing.T, host string) (annie, betty fwBox) {
	t.Helper()
	laWaitFor(t, "both edges' handlers to return", func() bool {
		return x.a.served.Load() == x.a.calls.Load() && x.b.served.Load() == x.b.calls.Load()
	})
	box := func(m *UsageMeter, obs *memAnalytics, rec *lockedRecorder) fwBox {
		var b fwBox
		b.use = m.Drain().Rows[host]
		all := obs.snap()
		b.obs = all[x.obs[obs]:]
		x.obs[obs] = len(all)
		rec.mu.Lock()
		seen := x.seen[rec]
		b.resp = append([]reqrec.Response(nil), rec.resp[seen[0]:]...)
		b.match = append([]reqrec.Match(nil), rec.match[seen[1]:]...)
		x.seen[rec] = [2]int{len(rec.resp), len(rec.match)}
		rec.mu.Unlock()
		return b
	}
	return box(x.aMeter, x.aObs, x.aRec), box(x.bMeter, x.bObs, x.bRec)
}

// wantNothing: the box recorded nothing at all.
func wantNothing(t *testing.T, step string, b fwBox) {
	t.Helper()
	if b.use.Requests != 0 || b.use.BytesOut != 0 || b.use.RateCeiling != 0 || b.use.RateShed != 0 ||
		len(b.obs) != 0 || len(b.resp) != 0 || len(b.match) != 0 {
		t.Fatalf("%s: the forwarding box recorded usage %+v, %d observations, %d responses, %d matches; want nothing",
			step, b.use, len(b.obs), len(b.resp), len(b.match))
	}
}

// wantOneDelivery: the box recorded one request of n bytes, as a hop, in
// usage, analytics and one response record of status.
func wantOneDelivery(t *testing.T, step string, b fwBox, n int, status int) {
	t.Helper()
	if b.use.Requests != 1 || b.use.BytesOut != int64(n) || b.use.HopRequests != 1 {
		t.Fatalf("%s: the holder metered %+v, want one hop request of %d bytes", step, b.use, n)
	}
	if len(b.obs) != 1 || b.obs[0].Bytes != int64(n) || b.obs[0].Status != status {
		t.Fatalf("%s: the holder observed %+v, want one observation of %d bytes, status %d", step, b.obs, n, status)
	}
	if len(b.resp) != 1 || b.resp[0].Status != status || len(b.match) != 0 {
		t.Fatalf("%s: the holder recorded responses %+v matches %+v, want one response %d", step, b.resp, b.match, status)
	}
}

func (x *fwScene) wantNote(t *testing.T, want ...fwNote) {
	t.Helper()
	got := x.aAct.noted()
	if len(got) != len(want) {
		t.Fatalf("notes = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("note %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// ---- the forward -------------------------------------------------------------

func TestFrontForwardReachesTheHolder(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	resp, body := x.fetch(t, fwHost, "/deep?q=1")
	if resp.StatusCode != http.StatusOK || body != "betty|"+fwHost+"|/deep" {
		t.Fatalf("GET = %d %q, want betty's 200", resp.StatusCode, body)
	}
	annie, betty := x.take(t, fwHost)
	wantNothing(t, "a forward", annie)
	// Metered as a hop: betty saw a verified one.
	wantOneDelivery(t, "a forward", betty, len(body), http.StatusOK)
	if n := x.aApp.n.Load(); n != 0 {
		t.Fatalf("annie's app saw %d requests", n)
	}
	if got := x.aAct.asked.Load(); got != 1 {
		t.Fatalf("annie asked its activator %d times, want 1", got)
	}
	// One hop: betty never asks where to send a hop.
	if got := x.bAct.asked.Load(); got != 0 {
		t.Fatalf("betty asked its activator %d times for a hop, want 0", got)
	}
	x.wantNote(t, fwNote{fwHost, ForwardResult{Outcome: ForwardDone, Ref: "betty", Status: http.StatusOK}})
}

func TestFrontForwardRunsNoLocalStep(t *testing.T) {
	x := newFwScene(t, fwOpts{})

	t.Run("a gate", func(t *testing.T) {
		cookie := gate.CookieName + "=" + gate.Mint(fwGatedHost, x.hash, time.Now().Add(time.Hour))
		resp, body := x.fetch(t, fwGatedHost, "/in", "Cookie", cookie)
		if resp.StatusCode != http.StatusOK || body != "betty|"+fwGatedHost+"|/in" {
			t.Fatalf("with the cookie = %d %q, want betty's 200", resp.StatusCode, body)
		}
		annie, betty := x.take(t, fwGatedHost)
		wantNothing(t, "a gated pass", annie)
		wantOneDelivery(t, "a gated pass", betty, len(body), http.StatusOK)

		calls := x.b.calls.Load()
		resp, body = x.fetch(t, fwGatedHost, "/in")
		if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, gate.LoginPath) {
			t.Fatalf("without the cookie = %d %q, want the login page", resp.StatusCode, body)
		}
		if got := x.b.calls.Load() - calls; got != 1 {
			t.Fatalf("betty saw %d requests for the refusal, want 1: annie's gate answered", got)
		}
		annie, betty = x.take(t, fwGatedHost)
		wantNothing(t, "a gated refusal", annie)
		wantOneDelivery(t, "a gated refusal", betty, len(body), http.StatusUnauthorized)
	})

	t.Run("b assets", func(t *testing.T) {
		step := func(name, method, path string, wantStatus int, hdr ...string) *http.Response {
			t.Helper()
			resp, body := x.do(t, method, fwAssetHost, path, hdr...)
			if resp.StatusCode != wantStatus {
				t.Fatalf("%s = %d %q, want %d", name, resp.StatusCode, body, wantStatus)
			}
			if method == http.MethodHead && body != "" {
				t.Fatalf("HEAD body = %q, want none", body)
			}
			annie, betty := x.take(t, fwAssetHost)
			wantNothing(t, name, annie)
			wantOneDelivery(t, name, betty, len(body), wantStatus)
			if got := betty.obs[0].Method; got != method {
				t.Fatalf("%s: the holder observed a %s", name, got)
			}
			return resp
		}
		// Carlos-Cache does not cross a hop (scrubBackhaulResponse), so the
		// catch is read off betty's store and app.
		get := step("GET", http.MethodGet, "/assets/app.js", http.StatusOK)
		appKey := assetcache.Key{Account: "abc", App: "shop", Gen: laGen, Host: fwAssetHost, Path: "/assets/app.js"}
		if _, ok := x.bStore.Get(appKey); !ok {
			t.Fatal("betty's asset cache did not catch the GET")
		}
		step("HEAD", http.MethodHead, "/assets/app.js", http.StatusOK)
		step("range", http.MethodGet, "/assets/app.js", http.StatusPartialContent, "Range", "bytes=0-4")
		step("conditional", http.MethodGet, "/assets/app.js", http.StatusNotModified, "If-None-Match", get.Header.Get("ETag"))
		if n := x.bApp.assetRequests.Load(); n != 1 {
			t.Fatalf("betty's app saw %d asset requests, want the one fill", n)
		}

		// Two coalesced GETs: the second waits on betty's fill.
		lead := x.fetchAsync(fwAssetHost, "/assets/held.js")
		e2eStarted(t, x.bApp.started, lead)
		rest := x.fetchAsync(fwAssetHost, "/assets/held.js")
		key := assetcache.Key{Account: "abc", App: "shop", Gen: laGen, Host: fwAssetHost, Path: "/assets/held.js"}
		laWaitFor(t, "the second GET to join betty's fill", func() bool { return flightWaitersOf(x.b.edge, key.ID()) == 1 })
		x.bApp.release()
		for _, ch := range []<-chan e2eResult{lead, rest} {
			if r := e2eAwait(t, ch); r.resp.StatusCode != http.StatusOK || r.body != fwAssetBody {
				t.Fatalf("coalesced GET = %d %q", r.resp.StatusCode, r.body)
			}
		}
		annie, betty := x.take(t, fwAssetHost)
		wantNothing(t, "coalesced", annie)
		if betty.use.Requests != 2 || betty.use.BytesOut != int64(2*len(fwAssetBody)) || len(betty.obs) != 2 || len(betty.resp) != 2 {
			t.Fatalf("coalesced: the holder metered %+v, %d observations, %d records; want two of %d bytes each",
				betty.use, len(betty.obs), len(betty.resp), len(fwAssetBody))
		}
		if n := x.bApp.heldRequests.Load(); n != 1 {
			t.Fatalf("betty's app saw %d requests for the coalesced path, want one fill", n)
		}

		// Annie filled nothing and asked its app nothing.
		if s := x.aStore.Stats(); s.Entries != 0 || s.Reserved != 0 {
			t.Fatalf("annie's asset store holds %+v", s)
		}
		if n := x.aApp.n.Load(); n != 0 {
			t.Fatalf("annie's app saw %d requests", n)
		}
		if s := x.bStore.Stats(); s.Entries != 2 {
			t.Fatalf("betty's asset store holds %+v, want the two paths", s)
		}
	})

	t.Run("c guard and not found", func(t *testing.T) {
		resp, body := x.fetch(t, fwHost, "/.env")
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(body, "betty|") {
			t.Fatalf("watched = %d %q, want betty's 200", resp.StatusCode, body)
		}
		annie, betty := x.take(t, fwHost)
		wantNothing(t, "watched", annie)
		if len(betty.match) != 1 || betty.match[0].Kind != reqrec.KindWatch || len(betty.resp) != 0 {
			t.Fatalf("watched: the holder recorded matches %+v responses %+v, want one watch match", betty.match, betty.resp)
		}

		resp, body = x.fetch(t, fwHost, "/missing")
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("missing = %d %q, want 404", resp.StatusCode, body)
		}
		annie, betty = x.take(t, fwHost)
		wantNothing(t, "not found", annie)
		wantOneDelivery(t, "not found", betty, len(body), http.StatusNotFound)
	})

	t.Run("d rate limit observed", func(t *testing.T) {
		x.fetch(t, fwRateHost, "/") // spends the backstop's one token, at betty
		x.take(t, fwRateHost)
		for i := range 3 {
			if resp, _ := x.fetch(t, fwRateHost, "/"); resp.StatusCode != http.StatusOK {
				t.Fatalf("request %d = %d, want observe mode to serve", i, resp.StatusCode)
			}
			annie, betty := x.take(t, fwRateHost)
			wantNothing(t, fmt.Sprintf("rate %d", i), annie)
			if betty.use.RateCeiling != 1 || betty.use.Requests != 1 {
				t.Fatalf("rate %d: the holder counted %+v, want one request over the backstop", i, betty.use)
			}
		}
		if n := x.aApp.n.Load(); n != 0 {
			t.Fatalf("annie's app saw %d requests", n)
		}
	})
}

// The activator's refusal (a suspect holder, which did not answer a forward
// moments ago) is answered at the front door as an unreachable forward is:
// 503, Retry-After: 10, the same body, and nothing else. No dial, no note,
// no request to either box's app, and no per-request step on either box:
// not the gate, the asset cache, the guards, the rate limit, usage,
// analytics or request records.
func TestFrontForwardSuspectRefusalRunsNoLocalStep(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	x.aAct.refuse = true
	var dials atomic.Int64
	old := forwardDial
	forwardDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dials.Add(1)
		return old(ctx, network, addr)
	}
	t.Cleanup(func() { forwardDial = old })
	cookie := gate.CookieName + "=" + gate.Mint(fwGatedHost, x.hash, time.Now().Add(time.Hour))
	calls := x.b.calls.Load()
	cases := []struct {
		name, host, path string
		hdr              []string
	}{
		{"plain", fwHost, "/", nil},
		{"gated without the cookie", fwGatedHost, "/in", nil},
		{"gated with the cookie", fwGatedHost, "/in", []string{"Cookie", cookie}},
		{"asset", fwAssetHost, "/assets/app.js", nil},
		{"watched path", fwHost, "/.env", nil},
		{"rate 1", fwRateHost, "/", nil},
		{"rate 2", fwRateHost, "/", nil},
	}
	for _, c := range cases {
		resp, body := x.fetch(t, c.host, c.path, c.hdr...)
		if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "10" ||
			body != "instance is waking elsewhere; retry shortly\n" {
			t.Fatalf("%s = %d Retry-After %q %q, want the front door's 503", c.name, resp.StatusCode, resp.Header.Get("Retry-After"), body)
		}
		if v := resp.Header.Values(holderHeader); len(v) != 0 {
			t.Fatalf("%s: %s = %q, want none", c.name, holderHeader, v)
		}
		annie, betty := x.take(t, c.host)
		wantNothing(t, c.name, annie)
		wantNothing(t, c.name, betty)
	}
	if n := dials.Load(); n != 0 {
		t.Fatalf("%d dials, want none", n)
	}
	if n := x.b.calls.Load() - calls; n != 0 {
		t.Fatalf("betty saw %d requests, want none", n)
	}
	if notes := x.aAct.noted(); len(notes) != 0 {
		t.Fatalf("notes = %+v, want none: nothing was forwarded", notes)
	}
	if got := x.aAct.asked.Load(); got != int64(len(cases)) {
		t.Fatalf("annie asked its activator %d times, want %d", got, len(cases))
	}
	if n, m := x.aApp.n.Load(), x.bApp.n.Load(); n != 0 || m != 0 {
		t.Fatalf("the apps saw %d and %d requests, want none", n, m)
	}
	if s := x.aStore.Stats(); s.Entries != 0 || s.Reserved != 0 {
		t.Fatalf("annie's asset store holds %+v", s)
	}
}

// The decision's Gen comes back in the forward's note.
func TestForwardHANoteCarriesTheGen(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	x.aAct.gen = 7
	if resp, _ := x.fetch(t, fwHost, "/"); resp.StatusCode != http.StatusOK {
		t.Fatalf("GET = %d", resp.StatusCode)
	}
	x.wantNote(t, fwNote{fwHost, ForwardResult{Outcome: ForwardDone, Ref: "betty", Gen: 7, Status: http.StatusOK}})
}

// The forward transport's dial gate: one dial in flight per holder address.
// Dials that arrive meanwhile wait for it; a failure answers them, and every
// dial until its forwardDialTimeout runs out, with no dial of their own; a
// success lets each dial its own.
func TestForwardDialGate(t *testing.T) {
	ctx := context.Background()
	t.Run("a failure answers its waiters and what follows", func(t *testing.T) {
		g := &forwardDialGate{}
		var dials atomic.Int64
		release := make(chan struct{})
		refused := errors.New("connection refused")
		connect := func(context.Context) (net.Conn, error) {
			if dials.Add(1) == 1 {
				<-release
			}
			return nil, refused
		}
		errs := make(chan error, 20)
		for range 20 {
			go func() { _, err := g.dial(ctx, connect); errs <- err }()
		}
		laWaitFor(t, "the first dial", func() bool { return dials.Load() == 1 })
		time.Sleep(50 * time.Millisecond)
		if n := dials.Load(); n != 1 {
			t.Fatalf("%d dials in flight, want 1", n)
		}
		close(release)
		for range 20 {
			if err := <-errs; !errors.Is(err, refused) {
				t.Fatalf("a waiter got %v, want the dial's error", err)
			}
		}
		if _, err := g.dial(ctx, connect); !errors.Is(err, refused) || dials.Load() != 1 {
			t.Fatalf("a dial right after the failure: %v with %d dials, want the failure and 1", err, dials.Load())
		}
		g.mu.Lock()
		g.last.until = time.Now() // the failure's time is up
		g.mu.Unlock()
		g.dial(ctx, connect)
		if n := dials.Load(); n != 2 {
			t.Fatalf("after the failure's time: %d dials, want 2", n)
		}
	})
	t.Run("a waiter out of time behind a dial never reports it unreachable", func(t *testing.T) {
		g := &forwardDialGate{}
		var dials atomic.Int64
		release := make(chan struct{})
		connect := func(context.Context) (net.Conn, error) {
			dials.Add(1)
			<-release
			a, b := net.Pipe()
			b.Close()
			return a, nil
		}
		first := make(chan error, 1)
		go func() {
			conn, err := g.dial(ctx, connect)
			if conn != nil {
				conn.Close()
			}
			first <- err
		}()
		laWaitFor(t, "the first dial", func() bool { return dials.Load() == 1 })
		short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		_, err := g.dial(short, connect)
		if !errors.Is(err, errForwardDialQueued) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a waiter out of time got %v, want errForwardDialQueued wrapping the deadline", err)
		}
		var connectErr *forwardConnectError
		if errors.As(err, &connectErr) {
			t.Fatalf("the queued waiter's error %v is a connect failure", err)
		}
		close(release)
		if err := <-first; err != nil {
			t.Fatalf("the first dial: %v", err)
		}
		if n := dials.Load(); n != 1 {
			t.Fatalf("%d dials, want 1: the waiter must not dial", n)
		}
	})
	// countingConnect is a connect that records the most dials in flight at
	// once; each dial n waits on hold(n), then answers with fail(n).
	countingConnect := func(hold func(n int64), fail func(n int64) error) (func(context.Context) (net.Conn, error), *atomic.Int64, *atomic.Int64) {
		var dials, inFlight, most atomic.Int64
		return func(context.Context) (net.Conn, error) {
			n := inFlight.Add(1)
			defer inFlight.Add(-1)
			for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
			}
			d := dials.Add(1)
			hold(d)
			if err := fail(d); err != nil {
				return nil, err
			}
			a, b := net.Pipe()
			b.Close()
			return a, nil
		}, &dials, &most
	}
	t.Run("after a success the next waiter takes the gate", func(t *testing.T) {
		g := &forwardDialGate{}
		release := []chan struct{}{make(chan struct{}), make(chan struct{})}
		gone := errors.New("connection refused")
		connect, dials, most := countingConnect(
			func(n int64) {
				if n <= 2 {
					<-release[n-1]
				}
			},
			func(n int64) error {
				if n == 2 {
					return gone
				}
				return nil
			})
		type result struct {
			conn net.Conn
			err  error
		}
		results := make(chan result, 5)
		for range 5 {
			go func() {
				conn, err := g.dial(ctx, connect)
				if conn != nil {
					conn.Close()
				}
				results <- result{conn, err}
			}()
		}
		laWaitFor(t, "the first dial", func() bool { return dials.Load() == 1 })
		time.Sleep(50 * time.Millisecond)
		if most.Load() != 1 || dials.Load() != 1 {
			t.Fatalf("before the first connected: %d dials, %d at once; want 1 and 1", dials.Load(), most.Load())
		}
		close(release[0]) // the first connects
		if r := <-results; r.err != nil {
			t.Fatalf("the first dial: %v", r.err)
		}
		// The next waiter takes the gate; the rest keep waiting.
		laWaitFor(t, "the second dial", func() bool { return dials.Load() == 2 })
		time.Sleep(50 * time.Millisecond)
		if most.Load() != 1 || dials.Load() != 2 {
			t.Fatalf("after the first connected: %d dials, %d at once; want 2 and 1", dials.Load(), most.Load())
		}
		select {
		case r := <-results:
			t.Fatalf("a waiter returned %v while the second dial was held", r.err)
		default:
		}
		close(release[1]) // the second fails: the holder is gone
		for i := range 4 {
			if r := <-results; !errors.Is(r.err, gone) {
				t.Fatalf("waiter %d after the second dial failed: %v, want its error", i, r.err)
			}
		}
		if dials.Load() != 2 || most.Load() != 1 {
			t.Fatalf("%d dials, %d at once; want 2 and 1", dials.Load(), most.Load())
		}
	})
	t.Run("a healthy burst dials one at a time", func(t *testing.T) {
		g := &forwardDialGate{}
		connect, dials, most := countingConnect(func(int64) { time.Sleep(5 * time.Millisecond) }, func(int64) error { return nil })
		errs := make(chan error, 10)
		for range 10 {
			go func() {
				conn, err := g.dial(ctx, connect)
				if conn != nil {
					conn.Close()
				}
				errs <- err
			}()
		}
		for range 10 {
			if err := <-errs; err != nil {
				t.Fatalf("a dial to a healthy holder: %v", err)
			}
		}
		if dials.Load() != 10 || most.Load() != 1 {
			t.Fatalf("%d dials, %d at once; want one each, one at a time", dials.Load(), most.Load())
		}
	})
	t.Run("a waiter's deadline bounds its queueing", func(t *testing.T) {
		g := &forwardDialGate{}
		release := make(chan struct{})
		defer close(release)
		go g.dial(ctx, func(context.Context) (net.Conn, error) {
			<-release
			a, b := net.Pipe()
			b.Close()
			return a, nil
		})
		laWaitFor(t, "the first dial", func() bool { g.mu.Lock(); defer g.mu.Unlock(); return g.last != nil })
		wctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := g.dial(wctx, func(dctx context.Context) (net.Conn, error) { <-dctx.Done(); return nil, dctx.Err() })
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
			t.Fatalf("a queued waiter past its deadline: %v after %v", err, time.Since(start))
		}
	})
	t.Run("a waiter's own deadline", func(t *testing.T) {
		g := &forwardDialGate{}
		release := make(chan struct{})
		defer close(release)
		go g.dial(ctx, func(context.Context) (net.Conn, error) { <-release; return nil, errors.New("late") })
		laWaitFor(t, "the first dial", func() bool { g.mu.Lock(); defer g.mu.Unlock(); return g.last != nil })
		wctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		if _, err := g.dial(wctx, func(context.Context) (net.Conn, error) { t.Error("the waiter dialled"); return nil, nil }); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a waiter past its deadline: %v", err)
		}
	})
	t.Run("the dial outlives its caller's hang-up", func(t *testing.T) {
		g := &forwardDialGate{}
		cctx, cancel := context.WithCancel(ctx)
		started := make(chan struct{})
		var sawCancel atomic.Bool
		done := make(chan struct{})
		go func() {
			defer close(done)
			g.dial(cctx, func(dctx context.Context) (net.Conn, error) {
				close(started)
				select {
				case <-dctx.Done():
					sawCancel.Store(true)
				case <-time.After(100 * time.Millisecond):
				}
				return nil, errors.New("refused")
			})
		}()
		<-started
		cancel()
		<-done
		if sawCancel.Load() {
			t.Fatal("the caller hanging up cancelled the dial its waiters share")
		}
	})
}

func TestForwardHAHolderLostHost(t *testing.T) {
	x := newFwScene(t, fwOpts{bettyLacks: true})
	resp, body := x.fetch(t, fwHost, "/")
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "2" {
		t.Fatalf("GET = %d Retry-After %q %q, want betty's no-route 503", resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
	if v := resp.Header.Values(holderHeader); len(v) != 0 {
		t.Fatalf("%s = %q, want none", holderHeader, v)
	}
	x.wantNote(t, fwNote{fwHost, ForwardResult{Outcome: ForwardDone, Ref: "betty", Status: http.StatusServiceUnavailable}})
	if n := x.aApp.n.Load(); n != 0 {
		t.Fatalf("annie's app saw %d requests", n)
	}
}

func TestFrontForwardSkips(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	local := func(t *testing.T, host, body string) {
		t.Helper()
		if !strings.HasPrefix(body, "annie|"+host+"|") {
			t.Fatalf("%s: body %q, want annie's own app", host, body)
		}
	}
	wantNotAsked := func(t *testing.T) {
		t.Helper()
		if n := x.aAct.asked.Load(); n != 0 {
			t.Fatalf("the activator was asked %d times", n)
		}
		if notes := x.aAct.noted(); len(notes) != 0 {
			t.Fatalf("notes = %+v", notes)
		}
	}
	direct := func(t *testing.T, r *http.Request, up upstream, hopped, isDoor bool) {
		t.Helper()
		rec := httptest.NewRecorder()
		if _, answered := x.a.edge.frontForwardHA(rec, r, fwHost, up, hopped, isDoor); answered {
			t.Fatal("frontForwardHA answered")
		}
		if rec.Code != http.StatusOK || rec.Body.Len() != 0 || len(rec.Header()) != 0 {
			t.Fatalf("frontForwardHA wrote %d %q %v", rec.Code, rec.Body.String(), rec.Header())
		}
	}
	haUp, ok := x.a.edge.lookupUpstream(fwHost)
	if !ok || !haUp.route.HA || !haUp.hibernating || haUp.regional != regionalNone {
		t.Fatalf("test bug: %s is not a local HA activator route: %+v", fwHost, haUp)
	}
	newReq := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "https://"+fwHost+"/", nil)
		r.RemoteAddr = "203.0.113.9:4000"
		return r
	}

	t.Run("verified hop", func(t *testing.T) {
		resp, body := x.fetch(t, fwHost, "/hop", hopHeader, "1", hopAuthHeader, signHop(x.key, fwHost, time.Now()))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("hop = %d %q", resp.StatusCode, body)
		}
		local(t, fwHost, body)
		r := newReq()
		direct(t, r.WithContext(withHopVerified(r.Context())), haUp, false, false)
		direct(t, newReq(), haUp, true, false)
		wantNotAsked(t)
	})
	t.Run("door call", func(t *testing.T) {
		r := newReq()
		r = r.WithContext(context.WithValue(r.Context(), doorCallerKey{}, doorCaller{Account: "abc", App: "shop"}))
		rec := httptest.NewRecorder()
		x.a.edge.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("door call = %d %q", rec.Code, rec.Body.String())
		}
		local(t, fwHost, rec.Body.String())
		direct(t, newReq(), haUp, false, true)
		wantNotAsked(t)
	})
	t.Run("from a tunnel", func(t *testing.T) {
		old := fromTunnel
		fromTunnel = func(context.Context) bool { return true }
		defer func() { fromTunnel = old }()
		direct(t, newReq(), haUp, false, false)
		wantNotAsked(t)
	})
	t.Run("regional name", func(t *testing.T) {
		for _, mode := range []regionalMode{regionalServe, regionalDeny} {
			up := haUp
			up.regional = mode
			direct(t, newReq(), up, false, false)
		}
		wantNotAsked(t)
	})
	t.Run("not HA", func(t *testing.T) {
		_, body := x.fetch(t, fwLegacyHost, "/")
		local(t, fwLegacyHost, body)
		up := haUp
		up.route.HA = false
		direct(t, newReq(), up, false, false)
		wantNotAsked(t)
	})
	t.Run("not activator-managed", func(t *testing.T) {
		if err := x.a.reg.SetHA(e2eHomedHost); err != nil {
			t.Fatal(err)
		}
		if err := x.a.edge.Reload(); err != nil {
			t.Fatal(err)
		}
		if up, ok := x.a.edge.lookupUpstream(e2eHomedHost); !ok || !up.route.HA || up.hibernating {
			t.Fatalf("test bug: %s is not an HA service route: %+v", e2eHomedHost, up)
		}
		resp, body := x.fetch(t, e2eHomedHost, "/")
		if resp.StatusCode != http.StatusOK || e2eParseApp(t, body).marker != e2eHomeMarker {
			t.Fatalf("service = %d %q, want annie's own", resp.StatusCode, body)
		}
		up := haUp
		up.hibernating = false
		direct(t, newReq(), up, false, false)
		wantNotAsked(t)
	})
	t.Run("an activator without the interface", func(t *testing.T) {
		y := newFwScene(t, fwOpts{aAct: fwPlainAct{}})
		calls := y.b.calls.Load()
		_, body := y.fetch(t, fwHost, "/")
		local(t, fwHost, body)
		if n := y.b.calls.Load() - calls; n != 0 {
			t.Fatalf("betty saw %d requests", n)
		}
	})
	if n := x.bApp.n.Load(); n != 0 {
		t.Fatalf("betty's app saw %d requests", n)
	}
}

func TestForwardHANotInView(t *testing.T) {
	x := newFwScene(t, fwOpts{aTarget: "carol"})
	if err := x.seed.Delete(context.Background(), "control/edges/carol.json"); err != nil {
		t.Fatal(err)
	}
	x.converge(t)
	if _, ok := x.a.homes.boxInView("carol", time.Now()); ok {
		t.Fatal("test bug: carol is in view")
	}
	calls := x.b.calls.Load()
	resp, body := x.fetch(t, fwHost, "/")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(body, "annie|") {
		t.Fatalf("GET = %d %q, want annie's own 200", resp.StatusCode, body)
	}
	if n := x.b.calls.Load() - calls; n != 0 {
		t.Fatalf("betty saw %d requests", n)
	}
	x.wantNote(t, fwNote{fwHost, ForwardResult{Outcome: ForwardNotInView, Ref: "carol"}})
	// Served here, it is recorded here.
	annie, _ := x.take(t, fwHost)
	if annie.use.Requests != 1 || annie.use.HopRequests != 0 {
		t.Fatalf("annie metered %+v, want its own one request", annie.use)
	}
}

func TestForwardHADialFailureIs503RetryTen(t *testing.T) {
	stall := func(t *testing.T) {
		t.Helper()
		old := forwardDial
		forwardDial = func(ctx context.Context, _, _ string) (net.Conn, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		t.Cleanup(func() { forwardDial = old })
	}
	forward := func(t *testing.T, x *fwScene) {
		t.Helper()
		start := time.Now()
		resp, body := x.fetch(t, fwHost, "/")
		took := time.Since(start)
		if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "10" ||
			body != "instance is waking elsewhere; retry shortly\n" {
			t.Fatalf("GET = %d Retry-After %q %q, want the unreachable 503", resp.StatusCode, resp.Header.Get("Retry-After"), body)
		}
		if took < forwardDialTimeout-100*time.Millisecond || took >= backhaulDialTimeout {
			t.Fatalf("the unreachable answer took %v, want about %v", took, forwardDialTimeout)
		}
		notes := x.aAct.noted()
		if len(notes) == 0 || notes[len(notes)-1] != (fwNote{fwHost, ForwardResult{Outcome: ForwardUnreachable, Ref: "betty"}}) {
			t.Fatalf("notes = %+v, want ForwardUnreachable last", notes)
		}
		if n := x.bApp.n.Load(); n != 0 {
			t.Fatalf("betty's app saw %d requests", n)
		}
	}
	// backhaulTo the same address: every box here is dialled on annie's
	// port, so the hop lands on annie, which serves it itself (a verified
	// hop is never forwarded). It succeeds whatever the forward's dial seam
	// does, because it dials through its own 5 s transport.
	backhaul := func(t *testing.T, x *fwScene) {
		t.Helper()
		dial, ok := x.a.homes.boxInView("betty", time.Now())
		if !ok {
			t.Fatal("test bug: betty is out of view")
		}
		r := httptest.NewRequest(http.MethodGet, "https://"+fwHost+"/hopped", nil)
		r.RemoteAddr = "203.0.113.9:4000"
		rec := httptest.NewRecorder()
		if !x.a.edge.backhaulTo(rec, r, fwHost, dial, "betty", backhaulOwner{}) {
			t.Fatal("backhaulTo did not answer")
		}
		if rec.Code != http.StatusOK || rec.Body.String() != "annie|"+fwHost+"|/hopped" {
			t.Fatalf("backhaulTo = %d %q, want the hop served", rec.Code, rec.Body.String())
		}
		bt, ok := x.a.edge.backhaulTransports.Load(dial)
		if !ok || bt.(*http.Transport).TLSHandshakeTimeout != backhaulDialTimeout {
			t.Fatalf("backhaul transport for %s = %v, want its 5 s one", dial, bt)
		}
	}
	wantTwoTransports := func(t *testing.T, x *fwScene) {
		t.Helper()
		dial, _ := x.a.homes.boxInView("betty", time.Now())
		bt, _ := x.a.edge.backhaulTransports.Load(dial)
		ft, ok := x.a.edge.forwardTransports.Load(dial)
		if !ok || ft == bt {
			t.Fatalf("forward transport %v, backhaul transport %v: want two", ft, bt)
		}
	}
	t.Run("forward then backhaul", func(t *testing.T) {
		x := newFwScene(t, fwOpts{})
		stall(t)
		forward(t, x)
		backhaul(t, x)
		wantTwoTransports(t, x)
	})
	t.Run("backhaul then forward", func(t *testing.T) {
		x := newFwScene(t, fwOpts{})
		stall(t)
		backhaul(t, x)
		forward(t, x)
		wantTwoTransports(t, x)
	})
}

// TestForwardHAQueuedPastTheDeadlineIsNotUnreachable: a request that waited
// out its deadline behind another request's dial gets the unreachable answer,
// but the forward is not reported unreachable, so a healthy holder whose dials
// are slow under a burst is never marked suspect by requests that never
// dialled it.
func TestForwardHAQueuedPastTheDeadlineIsNotUnreachable(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	old := forwardDial
	forwardDial = func(context.Context, string, string) (net.Conn, error) {
		return nil, fmt.Errorf("%w: %w", errForwardDialQueued, context.DeadlineExceeded)
	}
	t.Cleanup(func() { forwardDial = old })
	resp, body := x.fetch(t, fwHost, "/")
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "10" ||
		body != "instance is waking elsewhere; retry shortly\n" {
		t.Fatalf("GET = %d Retry-After %q %q, want the unreachable 503", resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
	notes := x.aAct.noted()
	if len(notes) == 0 || notes[len(notes)-1] != (fwNote{fwHost, ForwardResult{Outcome: ForwardCanceled, Ref: "betty"}}) {
		t.Fatalf("notes = %+v, want ForwardCanceled with no status last (not ForwardUnreachable)", notes)
	}
	if n := x.bApp.n.Load(); n != 0 {
		t.Fatalf("betty's app saw %d requests", n)
	}
}

func TestForwardHAReadsHolderHeader(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	n := 0
	note := func(t *testing.T, want ForwardResult) {
		t.Helper()
		n++
		notes := x.aAct.noted()
		if len(notes) != n || notes[n-1] != (fwNote{fwHost, want}) {
			t.Fatalf("notes = %+v, want %+v last", notes, want)
		}
	}
	// The platform's refusal on the holder keeps its header, to the client
	// and to the note.
	for _, ref := range []string{"carol", "none"} {
		resp, _ := x.fetch(t, fwHost, "/platform-held?ref="+ref)
		if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get(holderHeader) != ref {
			t.Fatalf("platform refusal = %d %s %q, want betty's 503 naming %s", resp.StatusCode, holderHeader, resp.Header.Get(holderHeader), ref)
		}
		note(t, ForwardResult{Outcome: ForwardDone, Ref: "betty", Status: http.StatusServiceUnavailable, Holder: ref})
	}
	// An app's own X-Carlos-Holder never leaves the holder: not to the
	// client, not into the note.
	for _, tc := range []struct {
		query  string
		status int
	}{{"ref=carol", http.StatusServiceUnavailable}, {"ref=none&status=200", http.StatusOK}} {
		resp, body := x.fetch(t, fwHost, "/holder?"+tc.query)
		if resp.StatusCode != tc.status || body != "held\n" {
			t.Fatalf("app %s = %d %q, want the app's %d", tc.query, resp.StatusCode, body, tc.status)
		}
		if v := resp.Header.Values(holderHeader); len(v) != 0 {
			t.Fatalf("app %s: the client received %s %q", tc.query, holderHeader, v)
		}
		note(t, ForwardResult{Outcome: ForwardDone, Ref: "betty", Status: tc.status})
	}
}

// An app's X-Carlos-Holder sent as a trailer, announced or not, never
// reaches the client and never names a holder; the app's other trailers do.
func TestForwardHAAppHolderTrailerNeverReachesTheClient(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	for i, announced := range []string{"1", "0"} {
		resp, body := x.fetch(t, fwHost, "/trailer-holder?announced="+announced)
		if resp.StatusCode != http.StatusOK || body != "trailed" {
			t.Fatalf("announced=%s: %d %q", announced, resp.StatusCode, body)
		}
		if _, ok := resp.Trailer[holderHeader]; ok {
			t.Fatalf("announced=%s: the client received the %s trailer: %v", announced, holderHeader, resp.Trailer)
		}
		for _, v := range resp.Header.Values("Trailer") {
			if strings.Contains(strings.ToLower(v), strings.ToLower(holderHeader)) {
				t.Fatalf("announced=%s: the response announces %s: %q", announced, holderHeader, v)
			}
		}
		if v := resp.Header.Values(holderHeader); len(v) != 0 {
			t.Fatalf("announced=%s: the client received the %s header %q", announced, holderHeader, v)
		}
		if got := resp.Trailer.Get("X-Kept"); got != "1" {
			t.Fatalf("announced=%s: X-Kept trailer = %q, want 1 (trailers %v): trailers must still cross", announced, got, resp.Trailer)
		}
		notes := x.aAct.noted()
		if len(notes) != i+1 || notes[i] != (fwNote{fwHost, ForwardResult{Outcome: ForwardDone, Ref: "betty", Status: http.StatusOK}}) {
			t.Fatalf("notes = %+v, want ForwardDone 200 with no holder", notes)
		}
	}
}

// The forward relays the encoding the client asked for, so the bytes the
// holder meters are the bytes the client receives: a client that asks for
// no compression gets identity bytes from both boxes.
func TestForwardHAHolderMetersTheBytesDelivered(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	tr := x.a.client.Transport.(*http.Transport).Clone()
	tr.DisableCompression = true
	client := &http.Client{Timeout: 30 * time.Second, Transport: tr}
	req, err := http.NewRequest(http.MethodGet, "https://"+fwHost+"/big", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || string(b) != fwBigBody || resp.Header.Get("Content-Encoding") != "" {
		t.Fatalf("GET = %d, %d bytes, Content-Encoding %q; want the identity page", resp.StatusCode, len(b), resp.Header.Get("Content-Encoding"))
	}
	annie, betty := x.take(t, fwHost)
	wantNothing(t, "a large page", annie)
	wantOneDelivery(t, "a large page", betty, len(b), http.StatusOK)
}

func TestForwardHAUpgradeSwitchesProtocols(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	raw, err := net.DialTimeout("tcp", x.a.tlsAddr, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := tls.Client(raw, &tls.Config{ServerName: fwHost, RootCAs: x.ca.pool, MinVersion: tls.VersionTLS12})
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "GET /socket HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", fwHost)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("handshake = %d, want 101", resp.StatusCode)
	}
	fmt.Fprint(c, "ping\n")
	if line, err := br.ReadString('\n'); err != nil || line != "betty:ping\n" {
		t.Fatalf("echo = %q %v, want betty's", line, err)
	}
	c.Close()
	laWaitFor(t, "the forward's note", func() bool { return len(x.aAct.noted()) == 1 })
	x.wantNote(t, fwNote{fwHost, ForwardResult{Outcome: ForwardDone, Ref: "betty", Status: http.StatusSwitchingProtocols}})
}

// fwRoundTripFunc keeps error timing deterministic at the signed hop boundary.
type fwRoundTripFunc func(*http.Request) (*http.Response, error)

func (f fwRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestForwardHAClientCanceledOutcome(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	dial, ok := x.a.homes.boxInView("betty", time.Now())
	if !ok {
		t.Fatal("betty out of view")
	}
	for _, kind := range []ForwardKind{Placement, Recovery, Holder} {
		for _, mode := range []string{"cancel", "deadline", "queued", "queued client deadline", "connect failure", "target hang"} {
			t.Run(fmt.Sprintf("kind=%d/%s", kind, mode), func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var deadlineCancel context.CancelFunc
				if strings.Contains(mode, "deadline") {
					ctx, deadlineCancel = context.WithTimeout(ctx, 10*time.Millisecond)
					defer deadlineCancel()
				}
				tr := &http.Transport{}
				tr.RegisterProtocol("https", fwRoundTripFunc(func(*http.Request) (*http.Response, error) {
					switch mode {
					case "cancel":
						cancel()
						return nil, context.Canceled
					case "deadline", "queued client deadline":
						<-ctx.Done()
						if mode == "queued client deadline" {
							return nil, &forwardConnectError{fmt.Errorf("%w: %w", errForwardDialQueued, ctx.Err())}
						}
						return nil, ctx.Err()
					case "queued":
						return nil, &forwardConnectError{fmt.Errorf("%w: %w", errForwardDialQueued, context.DeadlineExceeded)}
					case "connect failure":
						return nil, &forwardConnectError{context.DeadlineExceeded}
					default:
						return nil, errors.New("target hung after connecting")
					}
				}))
				x.a.edge.forwardTransports.Store(dial, tr)
				r := httptest.NewRequest(http.MethodGet, "https://"+fwHost+"/", nil).WithContext(ctx)
				rec := httptest.NewRecorder()
				d := ForwardDecision{Ref: "betty", Kind: kind, Gen: 7, PeerGen: 11}
				got := x.a.edge.forwardHA(rec, r, fwHost, d)
				want := ForwardDone
				wantStatus := http.StatusBadGateway
				if mode == "connect failure" {
					want, wantStatus = ForwardUnreachable, http.StatusServiceUnavailable
				} else if mode != "target hang" {
					want = ForwardCanceled
					if mode == "queued" {
						wantStatus = http.StatusServiceUnavailable
					}
				}
				if got != (ForwardResult{Outcome: want, Ref: d.Ref, Kind: kind, Gen: d.Gen, PeerGen: d.PeerGen}) || rec.Code != wantStatus {
					t.Fatalf("result=%+v status=%d, want outcome=%d status=%d", got, rec.Code, want, wantStatus)
				}
			})
		}
	}
}

func TestForwardDialObservationCompletionOrder(t *testing.T) {
	for _, firstFailure := range []bool{false, true} {
		t.Run(fmt.Sprint(firstFailure), func(t *testing.T) {
			var reports atomic.Int32
			o := &forwardDialObservation{report: func() { reports.Add(1) }}
			o.update(firstFailure, !firstFailure)
			if reports.Load() != 0 {
				t.Fatal("reported with only one outcome")
			}
			o.update(!firstFailure, firstFailure)
			var wg sync.WaitGroup
			for range 20 {
				wg.Go(func() { o.update(true, true) })
			}
			wg.Wait()
			if reports.Load() != 1 {
				t.Fatalf("reports=%d", reports.Load())
			}
		})
	}
}

// ResponseRecorder treats the first 1xx as final; a real HTTP server does not.
type fwFinalRecorder struct{ *httptest.ResponseRecorder }

func (w fwFinalRecorder) WriteHeader(status int) {
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		return
	}
	w.ResponseRecorder.WriteHeader(status)
}

// ShortenHolderSilenceForTest sets the time a connected holder may send no
// final headers before it is reported silent (holderHeaderSuspectAfter,
// 3 s in production) to d until the test ends. A test that needs the report
// shortens the window and waits for the report, not three seconds.
func ShortenHolderSilenceForTest(t *testing.T, d time.Duration) {
	t.Helper()
	old := holderHeaderSuspectAfter
	holderHeaderSuspectAfter = d
	t.Cleanup(func() { holderHeaderSuspectAfter = old })
}

// ForwardHolderForTest keeps the real signed-hop proxy and callback path while
// redirecting its TLS transport to a loopback test server. The external-package
// witness uses this to connect the edge to the real activator without a cycle.
func ForwardHolderForTest(t *testing.T, fw HAForwarder, handler http.Handler, checks ...func(*httptest.ResponseRecorder)) func(context.Context, ForwardDecision) ForwardResult {
	t.Helper()
	x := newFwScene(t, fwOpts{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.TLSClientConfig.ServerName = "example.com"
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	t.Cleanup(tr.CloseIdleConnections)
	dial, ok := x.a.homes.boxInView("betty", time.Now())
	if !ok {
		t.Fatal("betty out of view")
	}
	x.a.edge.forwardTransports.Store(dial, tr)
	return func(ctx context.Context, d ForwardDecision) ForwardResult {
		r := httptest.NewRequest(http.MethodPost, "https://"+fwHost+"/write", strings.NewReader("one write")).WithContext(ctx)
		rec := httptest.NewRecorder()
		result := x.a.edge.forwardHAAndNote(fwFinalRecorder{rec}, r, fwHost, registry.Route{Host: fwHost}, fw, d)
		if ctx.Err() == nil {
			for _, check := range checks {
				check(rec)
			}
		}
		return result
	}
}

func TestCanceledHolderDoesNotConfirm(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	dial, _ := x.a.homes.boxInView("betty", time.Now())
	for _, mode := range []string{"before dial", "queue", "queue deadline", "after connect"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if mode == "before dial" {
				cancel()
			}
			tr := &http.Transport{}
			tr.RegisterProtocol("https", fwRoundTripFunc(func(*http.Request) (*http.Response, error) {
				if mode == "queue deadline" {
					return nil, &forwardConnectError{errForwardDialQueued}
				}
				cancel()
				if mode == "queue" {
					return nil, &forwardConnectError{fmt.Errorf("%w: %w", errForwardDialQueued, ctx.Err())}
				}
				return nil, ctx.Err()
			}))
			x.a.edge.forwardTransports.Store(dial, tr)
			fw := &fwAct{}
			r := httptest.NewRequest(http.MethodPost, "https://"+fwHost+"/write", strings.NewReader("one write")).WithContext(ctx)
			d := ForwardDecision{Ref: "betty", Gen: 7, PeerGen: 11}
			got := x.a.edge.forwardHAAndNote(httptest.NewRecorder(), r, fwHost, registry.Route{Host: fwHost}, fw, d)
			if got.Outcome != ForwardCanceled || got.Status != 0 {
				t.Fatalf("canceled holder result: %+v", got)
			}
			if notes := fw.noted(); len(notes) != 1 || notes[0].res != got {
				t.Fatalf("synthetic reachability evidence: %+v", notes)
			}
		})
	}
}

func TestSlowHolderResponseIsNotAborted(t *testing.T) {
	for _, informational := range []bool{false, true} {
		t.Run(fmt.Sprint(informational), func(t *testing.T) {
			ShortenHolderSilenceForTest(t, 100*time.Millisecond)
			fw := &fwAct{noteC: make(chan fwNote, 8)}
			started, headers, body := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var writes atomic.Int32
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			forward := ForwardHolderForTest(t, fw, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writes.Add(1)
				if informational {
					w.WriteHeader(http.StatusEarlyHints)
				}
				close(started)
				select {
				case <-headers:
				case <-r.Context().Done():
					return
				}
				w.WriteHeader(http.StatusCreated)
				w.(http.Flusher).Flush()
				select {
				case <-body:
				case <-r.Context().Done():
					return
				}
				io.WriteString(w, "original response")
			}), func(rec *httptest.ResponseRecorder) {
				if rec.Code != http.StatusCreated || rec.Body.String() != "original response" {
					t.Errorf("original response not delivered: %d %q", rec.Code, rec.Body.String())
				}
			})
			done := make(chan ForwardResult, 1)
			go func() { done <- forward(ctx, ForwardDecision{Ref: "betty", Gen: 7, PeerGen: 11}) }()
			select {
			case <-started:
			case got := <-done:
				t.Fatalf("request ended before reaching server: %+v", got)
			case <-time.After(5 * time.Second):
				t.Fatal("server never received request")
			}
			fw.nextNote(t)
			notes := fw.noted()
			if len(notes) != 1 || notes[0].res.Outcome != ForwardSilent || notes[0].res.Gen != 7 || notes[0].res.Ref != "betty" || notes[0].host != fwHost {
				cancel()
				<-done
				t.Fatalf("no final headers must report silence once: %+v", notes)
			}
			select {
			case got := <-done:
				t.Fatalf("slow request aborted: %+v", got)
			default:
			}
			if !informational {
				// The observation must still allow an app far slower than
				// its window: six more windows after the report, as the
				// three-second window allowed a twenty-second app.
				time.Sleep(6 * holderHeaderSuspectAfter)
			}
			close(headers)
			fw.nextNote(t)
			notes = fw.noted()
			if len(notes) != 2 || notes[1].res.Status != http.StatusCreated || notes[1].res.Outcome != ForwardDone {
				cancel()
				<-done
				t.Fatalf("final headers not observed before body: %+v", notes)
			}
			select {
			case got := <-done:
				t.Fatalf("stream interrupted: %+v", got)
			default:
			}
			close(body)
			if got := <-done; got.Status != http.StatusCreated || got.Outcome != ForwardDone || writes.Load() != 1 {
				t.Fatalf("original POST: %+v, writes=%d", got, writes.Load())
			}
			if len(fw.noted()) != 2 {
				t.Fatalf("duplicate observation: %+v", fw.noted())
			}
		})
	}
}

func TestCanceledHolderDoesNotConfirmNearThreshold(t *testing.T) {
	// Cancelled 200 ms before the window ends and checked 300 ms after
	// cancelling, the margins the three-second window had.
	ShortenHolderSilenceForTest(t, 500*time.Millisecond)
	fw := &fwAct{}
	started := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	forward := ForwardHolderForTest(t, fw, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	done := make(chan ForwardResult, 1)
	go func() { done <- forward(ctx, ForwardDecision{Ref: "betty", Gen: 7}) }()
	select {
	case <-started:
	case got := <-done:
		t.Fatalf("forward failed: %+v", got)
	case <-time.After(5 * time.Second):
		t.Fatal("no request")
	}
	time.Sleep(holderHeaderSuspectAfter - 200*time.Millisecond)
	cancel()
	if got := <-done; got.Outcome != ForwardCanceled {
		t.Fatalf("canceled: %+v", got)
	}
	time.Sleep(300 * time.Millisecond)
	if notes := fw.noted(); len(notes) != 1 || notes[0].res.Outcome != ForwardCanceled {
		t.Fatalf("callback after cancellation: %+v", notes)
	}
}

func TestSlowHolderResponseIsNotAbortedAfterHeaderDisconnect(t *testing.T) {
	fw := &fwAct{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	forward := ForwardHolderForTest(t, fw, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	done := make(chan ForwardResult, 1)
	go func() { done <- forward(ctx, ForwardDecision{Ref: "betty", Gen: 7}) }()
	deadline := time.Now().Add(2 * time.Second)
	for len(fw.noted()) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	if got := <-done; got.Status != 201 || got.Outcome != ForwardDone {
		t.Fatalf("disconnect lost observed headers: %+v", got)
	}
	if notes := fw.noted(); len(notes) != 1 || notes[0].res.Status != 201 {
		t.Fatalf("synthetic status-zero note: %+v", notes)
	}
}

func TestSilentHolderObservationJoinsCallback(t *testing.T) {
	ShortenHolderSilenceForTest(t, 100*time.Millisecond)
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	ctx, stop := observeHolderHeaders(t.Context(), func() {
		calls.Add(1)
		close(started)
		<-release
	})
	httptrace.ContextClientTrace(ctx).GotConn(httptrace.GotConnInfo{})
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		close(release)
		stop()
		t.Fatal("no silent callback")
	}
	joined := make(chan struct{})
	go func() { stop(); close(joined) }()
	select {
	case <-joined:
		close(release)
		t.Fatal("disposed an active callback")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	select {
	case <-joined:
	case <-time.After(time.Second):
		t.Fatal("callback not joined")
	}
	stop()
	if calls.Load() != 1 {
		t.Fatal("duplicate silent callback")
	}
}
