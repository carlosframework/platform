package edge

// Tunnel WebSockets (#471) Task 3: the hub's registry of open upgrades, the
// reservation and its exactly-once release, the per-route tenancy record,
// the channel's capability and the scrub of client-sent marker headers.
// Task 5 switches the hub's marker on (tunnel_upgrade_test.go); these tests
// drive the registry directly.
//
// Accounts: fwdOwner ("bah") owns fleets home and away; fwdOther ("baj")
// is the second, valid non-ops account, used for the -tunnel row.

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

const upHost = "shop.example.com"

// upTenancy is the forward row's tenancy as Reload must record it.
var upTenancy = tenancy{ArmForward, fwdOwner, "shop", "home", "", ""}

// upgradeScene is forwardHubAndBox with the forward row for upHost and a
// local instance row (the zero tenancy) on the hub, and the hub's channel
// connection for home/box-1.
func upgradeScene(t *testing.T) (hub *Edge, tc *tunnelConn) {
	t.Helper()
	_, hub, _ = forwardHubAndBox(t, []registry.Route{
		forwardRow(upHost, "home", fwdOwner),
		{Host: "local.example.com", Kind: "instance", Status: "ready", Socket: "/run/carlos/local.sock", Account: fwdOwner, App: "local"},
	}, nil, namedHandler("box-1"))
	tc = hub.tunnels.channel("home/box-1")
	if tc == nil {
		t.Fatal("home/box-1 has no channel connection")
	}
	return hub, tc
}

// openCount is the registry's count for tc, and whether it has an entry.
func openCount(e *Edge, tc *tunnelConn) (int, bool) {
	e.open.mu.Lock()
	defer e.open.mu.Unlock()
	n, ok := e.open.perConn[tc]
	return n, ok
}

// heldFor is how many reservations the registry holds for host.
func heldFor(e *Edge, host string) int {
	e.open.mu.Lock()
	defer e.open.mu.Unlock()
	return len(e.open.byHost[host])
}

// countingCloser counts its Close calls.
type countingCloser struct{ n atomic.Int32 }

func (c *countingCloser) Close() error { c.n.Add(1); return nil }

func TestTenancyComesFromReloadsArm(t *testing.T) {
	const sock = "/run/carlos/shop-home.sock"
	_, hub, _ := forwardHubAndBox(t, []registry.Route{
		forwardRow(upHost, "home", fwdOwner),
		{Host: "t.example.com", Kind: "instance", Status: "ready", Tunnel: "t1", Account: fwdOther, App: "blog"},
		// A fleet-placed instance (ArmFleet) and a platform alias of it.
		{Host: "src.example.com", Kind: "instance", Status: "ready", Socket: sock,
			Region: registry.PlacementTarget("home"), Account: fwdOwner, App: "shop"},
		{Host: "alias.example.com", Kind: "instance", Status: "ready", Socket: sock,
			Region: registry.PlacementTarget("home"), Account: fwdOwner, App: "shop", Platform: true},
		{Host: "local.example.com", Kind: "instance", Status: "ready", Socket: "/run/carlos/local.sock",
			Account: fwdOwner, App: "local"},
	}, nil, namedHandler("box-1"))
	// An attached hostname of the forward row (the alias fold).
	if err := hub.reg.UpsertAlias(registry.RouteAlias{Alias: "www.example.com", Host: upHost, Account: fwdOwner, App: "shop"}); err != nil {
		t.Fatal(err)
	}
	if err := hub.Reload(); err != nil {
		t.Fatal(err)
	}
	fleetTen := tenancy{ArmFleet, fwdOwner, "shop", "home", "", ""}
	for host, want := range map[string]tenancy{
		upHost:              upTenancy,
		"www.example.com":   upTenancy,
		"t.example.com":     {ArmTunnel, fwdOther, "blog", "", "t1", ""},
		"src.example.com":   fleetTen,
		"alias.example.com": fleetTen,
		"local.example.com": {},
	} {
		up, ok := hub.lookupUpstreamPath(host, "/cable")
		if !ok {
			t.Errorf("%s: no entry in the hub's map", host)
			continue
		}
		if up.tenancy != want {
			t.Errorf("%s: tenancy %+v, want %+v", host, up.tenancy, want)
		}
	}
	if up := hub.current()["alias.example.com"]; !up.platformAlias {
		t.Error("alias.example.com was not folded as a platform alias")
	}
	if up := hub.current()["www.example.com"]; !up.alias || up.platformAlias {
		t.Error("www.example.com was not folded as an attached hostname")
	}
}

func TestReserveUpgradeChecksTenancyAndCap(t *testing.T) {
	hub, tc := upgradeScene(t)
	hub.tunnels.upgradeCap = 2
	adm := upgradeAdmission{Host: upHost, Path: "/cable", Tenancy: upTenancy}
	ctx := context.Background()

	var held []*upgradeReservation
	for i := 1; i <= 2; i++ {
		r, sctx, err := hub.reserveUpgrade(ctx, adm, tc, hub.tunnels.upgradeCap)
		if err != nil {
			t.Fatalf("reservation %d: %v, want admitted under the cap of 2", i, err)
		}
		if sctx == nil || sctx.Err() != nil {
			t.Fatalf("reservation %d: stream context %v, want a live one", i, sctx)
		}
		held = append(held, r)
	}
	if _, _, err := hub.reserveUpgrade(ctx, adm, tc, hub.tunnels.upgradeCap); !errors.Is(err, errTunnelBusy) {
		t.Fatalf("reservation 3: %v, want errTunnelBusy", err)
	}
	if n, _ := openCount(hub, tc); n != 2 {
		t.Fatalf("count after the refusal = %d, want 2", n)
	}
	held[0].release(relBody)
	r, _, err := hub.reserveUpgrade(ctx, adm, tc, hub.tunnels.upgradeCap)
	if err != nil {
		t.Fatalf("after one release: %v, want admitted", err)
	}
	held = append(held[1:], r)

	// Stale: the admission names fleet away; the host is served for home.
	stale := adm
	stale.Tenancy.Fleet = "away"
	if _, _, err := hub.reserveUpgrade(ctx, stale, tc, 10); !errors.Is(err, errTenancyStale) {
		t.Fatalf("stale admission: %v, want errTenancyStale", err)
	}
	// A host the map does not serve at all.
	gone := adm
	gone.Host = "gone.example.com"
	if _, _, err := hub.reserveUpgrade(ctx, gone, tc, 10); !errors.Is(err, errTenancyStale) {
		t.Fatalf("unserved host: %v, want errTenancyStale", err)
	}
	// A host served with no tunnel (the zero tenancy) is never reserved,
	// even by an admission that names that zero tenancy.
	if _, ok := hub.lookupUpstreamPath("local.example.com", "/cable"); !ok {
		t.Fatal("local.example.com is not served")
	}
	if _, _, err := hub.reserveUpgrade(ctx, upgradeAdmission{Host: "local.example.com", Path: "/cable"}, tc, 10); !errors.Is(err, errTenancyStale) {
		t.Fatalf("zero tenancy: %v, want errTenancyStale", err)
	}
	if n, _ := openCount(hub, tc); n != 2 || heldFor(hub, upHost) != 2 {
		t.Fatalf("count %d, held %d after the stale refusals, want 2 and 2", n, heldFor(hub, upHost))
	}
	// Control on the same fixture and the same cap: the current tenancy is
	// admitted.
	r, _, err = hub.reserveUpgrade(ctx, adm, tc, 10)
	if err != nil {
		t.Fatalf("control: %v, want admitted", err)
	}
	held = append(held, r)
	for _, r := range held {
		r.release(relBody)
	}
	if n, ok := openCount(hub, tc); ok || n != 0 || heldFor(hub, upHost) != 0 {
		t.Fatalf("after releasing all: count %d (entry %v), held %d; want no entry and 0", n, ok, heldFor(hub, upHost))
	}
}

func TestReleaseIsExactlyOnce(t *testing.T) {
	hub, tc := upgradeScene(t)
	adm := upgradeAdmission{Host: upHost, Path: "/cable", Tenancy: upTenancy}
	inbound, cancelInbound := context.WithCancel(context.Background())
	defer cancelInbound()
	r, sctx, err := hub.reserveUpgrade(inbound, adm, tc, 10)
	if err != nil {
		t.Fatal(err)
	}
	// A second reservation on the same connection stays open, so a double
	// decrement shows as a count of 0 rather than hiding at the floor.
	other, _, err := hub.reserveUpgrade(context.Background(), adm, tc, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer other.release(relBody)
	pipe, body := &countingCloser{}, &countingCloser{}
	r.attach(pipe, body)
	if got := r.firstReleaser(); got != relNone {
		t.Fatalf("firstReleaser before any release = %v, want relNone", got)
	}

	r.release(relBody)
	r.release(relSweep)
	cancelInbound() // the backstop
	r.release(relTransport)

	if sctx.Err() == nil {
		t.Error("the stream context is still live after release")
	}
	if n, _ := openCount(hub, tc); n != 1 {
		t.Fatalf("count = %d, want 1 (the other reservation): one release decrements once", n)
	}
	if got := heldFor(hub, upHost); got != 1 {
		t.Fatalf("held for %s = %d, want 1", upHost, got)
	}
	if got := r.firstReleaser(); got != relBody {
		t.Fatalf("firstReleaser = %v, want relBody", got)
	}
	if p, b := pipe.n.Load(), body.n.Load(); p != 1 || b != 1 {
		t.Fatalf("pipe closed %d times, body %d, want 1 and 1", p, b)
	}
	// Attached after release: closed at once, still once each.
	late1, late2 := &countingCloser{}, &countingCloser{}
	r.attach(late1, late2)
	if late1.n.Load() != 1 || late2.n.Load() != 1 {
		t.Fatalf("attach after release closed %d and %d, want 1 and 1", late1.n.Load(), late2.n.Load())
	}
}

func TestBackstopReleasesOnRequestEnd(t *testing.T) {
	hub, tc := upgradeScene(t)
	adm := upgradeAdmission{Host: upHost, Path: "/cable", Tenancy: upTenancy}
	inbound, cancelInbound := context.WithCancel(context.Background())
	r, sctx, err := hub.reserveUpgrade(inbound, adm, tc, 10)
	if err != nil {
		t.Fatal(err)
	}
	body := &countingCloser{}
	r.attach(nil, body)
	if n, _ := openCount(hub, tc); n != 1 {
		t.Fatalf("count = %d, want 1", n)
	}
	cancelInbound()
	deadline := time.Now().Add(time.Second)
	for {
		n, ok := openCount(hub, tc)
		if !ok && n == 0 && r.firstReleaser() == relBackstop {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("1 s after the request ended: count %d (entry %v), firstReleaser %v; want released by the backstop", n, ok, r.firstReleaser())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if sctx.Err() == nil || body.n.Load() != 1 || heldFor(hub, upHost) != 0 {
		t.Fatalf("after the backstop: stream ctx %v, body closed %d, held %d", sctx.Err(), body.n.Load(), heldFor(hub, upHost))
	}
}

// stuckConn is a box's end of the tunnel that can stop reading: once stuck
// is closed, the read in flight takes one more write and never returns, so
// every later hub write blocks on the unbuffered pipe.
type stuckConn struct {
	net.Conn
	stuck, absorbed, unstick chan struct{}
	once                     sync.Once
}

func (c *stuckConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	select {
	case <-c.stuck:
		c.once.Do(func() { close(c.absorbed) })
		<-c.unstick
		return 0, net.ErrClosed
	default:
	}
	return n, err
}

// stuckPair serves handler (through Mark, as Loop does) on a tunnel whose
// box end can be made to stop reading.
//
//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
func stuckPair(t *testing.T, handler http.Handler) (*http2.ClientConn, *stuckConn) {
	t.Helper()
	boxEnd, hubEnd := net.Pipe()
	sc := &stuckConn{Conn: boxEnd, stuck: make(chan struct{}), absorbed: make(chan struct{}), unstick: make(chan struct{})}
	go tunnelclient.ServeWith(sc, tunnelclient.Mark(handler), tunnelclient.DefaultLimits)
	//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
	cc, err := (&http2.Transport{}).NewClientConn(hubEnd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		select {
		case <-sc.unstick:
		default:
			close(sc.unstick)
		}
		hubEnd.Close()
		boxEnd.Close()
		cc.Close()
	})
	return cc, sc
}

func wsRequest() *http.Request {
	req, _ := http.NewRequest("GET", "https://"+upHost+"/cable", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	return req
}

// Task 2's carry: release cancels the stream context before it closes the
// body, because x/net's body Close returns at once only after that context
// has ended; otherwise it waits for a stream cleanup that a stuck tunnel
// never lets finish.
func TestReleaseOnAStuckTunnelDoesNotBlock(t *testing.T) {
	hub, tc := upgradeScene(t)
	cc, sc := stuckPair(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, brw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		brw.Flush()
		io.Copy(io.Discard, conn)
	}))
	r, sctx, err := hub.reserveUpgrade(context.Background(), upgradeAdmission{Host: upHost, Path: "/cable", Tenancy: upTenancy}, tc, 10)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := tunnelclient.RoundTripUpgrade(sctx, cc, wsRequest())
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("RoundTripUpgrade = %v, %v; want the 101", resp, err)
	}
	up := resp.Body.(*tunnelclient.UpgradeConn)
	r.attach(nil, up)

	// Wedge the tunnel: the box stops reading; the write below is the last
	// one it takes.
	close(sc.stuck)
	go up.Write([]byte("x"))
	select {
	case <-sc.absorbed:
	case <-time.After(2 * time.Second):
		t.Fatal("the box never took the last write")
	}

	done := make(chan struct{})
	go func() {
		r.release(relBody)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("release blocked on a stuck tunnel for 2 s")
	}
	if n, ok := openCount(hub, tc); ok || n != 0 {
		t.Fatalf("count %d (entry %v) after release, want no entry", n, ok)
	}
}

// Task 2's carry: the reservation's context, passed to RoundTripUpgrade,
// reaches the in-band read: a release while the box has hijacked and not
// answered ends the handshake and resets the stream.
func TestReleaseEndsTheHandshakeRead(t *testing.T) {
	hub, tc := upgradeScene(t)
	hijacked := make(chan struct{})
	boxErr := make(chan error, 1)
	cc, _ := stuckPair(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		close(hijacked)
		_, err = conn.Read(make([]byte, 1))
		boxErr <- err
	}))
	r, sctx, err := hub.reserveUpgrade(context.Background(), upgradeAdmission{Host: upHost, Path: "/cable", Tenancy: upTenancy}, tc, 10)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		resp *http.Response
		err  error
	}
	got := make(chan result, 1)
	go func() {
		resp, err := tunnelclient.RoundTripUpgrade(sctx, cc, wsRequest())
		got <- result{resp, err}
	}()
	select {
	case <-hijacked:
	case <-time.After(2 * time.Second):
		t.Fatal("the box never hijacked")
	}
	r.release(relSweep)
	select {
	case res := <-got:
		if res.err == nil {
			t.Fatalf("RoundTripUpgrade = %v, nil; want an error after release", res.resp.Status)
		}
	case <-time.After(time.Second):
		t.Fatal("RoundTripUpgrade did not return within 1 s of release")
	}
	select {
	case err := <-boxErr:
		if err == nil || errors.Is(err, io.EOF) {
			t.Fatalf("box Read = %v, want the stream's reset", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the box's Read did not fail within 1 s: the stream was not reset")
	}
}

func TestRegistrationRecordsCaps(t *testing.T) {
	hubURL, hub, _ := forwardHubAndBox(t, nil, nil, namedHandler("box-1"))
	// The real Loop advertises the capability.
	if tc := hub.tunnels.channel("home/box-1"); tc == nil || tc.caps != tunnelclient.CapUpgrade {
		t.Fatalf("home/box-1 caps = %+v, want %q", tc, tunnelclient.CapUpgrade)
	}
	// A registration written by hand, without the header (an old box).
	u, err := url.Parse(hubURL)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	req := tunnelReq("t1", fwdT1Tok)
	req.Host = hub.tunnels.Host()
	if err := req.Write(conn); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("registration = %v, %v; want 101", resp, err)
	}
	// No check that br is empty here: the hub writes the h2 preface straight
	// after the 101, so the read above may already hold it, depending only on
	// timing. The box serves what br over-read first, as tunnelclient.Dial does.
	go tunnelclient.ServeWith(&readerConn{Conn: conn, r: io.MultiReader(br, conn)}, namedHandler("old"), tunnelclient.DefaultLimits)
	waitForTunnelState(t, hub.tunnels, "t1", "connected", e2eReconnectBound)
	tc := hub.tunnels.channel("t1")
	if tc == nil || tc.caps != "" {
		t.Fatalf("t1 caps = %+v, want \"\"", tc)
	}
}

// boxView is what the box's handler saw of one request.
type boxView struct {
	method, upgrade string
	isUpgrade       bool
	markers         []string
	keys            []string
}

type viewRecorder struct {
	mu   sync.Mutex
	seen []boxView
}

func (v *viewRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var markers, keys []string
	for k := range r.Header {
		keys = append(keys, k)
		if strings.EqualFold(k, tunnelclient.UpgradeHeader) || strings.EqualFold(k, tunnelclient.UpgradedHeader) {
			markers = append(markers, k)
		}
	}
	slices.Sort(keys)
	v.mu.Lock()
	v.seen = append(v.seen, boxView{r.Method, r.Header.Get("Upgrade"), isUpgradeRequest(r), markers, keys})
	v.mu.Unlock()
	io.WriteString(w, "ok")
}

func (v *viewRecorder) last(t *testing.T) boxView {
	t.Helper()
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.seen) == 0 {
		t.Fatal("the box saw no request")
	}
	return v.seen[len(v.seen)-1]
}

func TestTheMarkersAreScrubbedAtTheHub(t *testing.T) {
	rec := &viewRecorder{}
	local := &viewRecorder{}
	localAddr := startPolBackend(t, local)
	hubURL, hub, _ := forwardHubAndBox(t, []registry.Route{
		forwardRow(upHost, "home", fwdOwner),
		{Host: "t.example.com", Kind: "instance", Status: "ready", Tunnel: "t1", Account: fwdOwner, App: "shop"},
		{Host: "local.example.com", Kind: "instance", Status: "ready", Addr: localAddr, Account: fwdOwner, App: "local"},
	}, nil, rec)
	stopT1 := startFakeRemoteHost(t, hubURL, "t1", fwdT1Tok, rec)
	t.Cleanup(stopT1)
	waitForTunnelState(t, hub.tunnels, "t1", "connected", e2eReconnectBound)

	get := func(host string, marked bool) {
		t.Helper()
		req, err := http.NewRequest("GET", hubURL+"/cable", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		if marked {
			req.Header.Set(tunnelclient.UpgradeHeader, "websocket")
			req.Header.Set(tunnelclient.UpgradedHeader, "1")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(b) != "ok" {
			t.Fatalf("GET %s (marked %v) = %d %q, want the box's 200", host, marked, resp.StatusCode, b)
		}
	}
	for _, host := range []string{upHost, "t.example.com"} {
		get(host, false)
		control := rec.last(t)
		get(host, true)
		got := rec.last(t)
		if len(got.markers) != 0 || got.isUpgrade || got.upgrade != "" || got.method != "GET" {
			t.Errorf("%s: the box saw %+v, want a plain GET with neither marker", host, got)
		}
		if !slices.Equal(got.keys, control.keys) || got.method != control.method || got.isUpgrade != control.isUpgrade {
			t.Errorf("%s: marked request reached the box as %+v, the control as %+v", host, got, control)
		}
	}
	// The edge's own delete, on an arm with no tunnel Rewrite.
	get("local.example.com", false)
	control := local.last(t)
	get("local.example.com", true)
	got := local.last(t)
	if slices.Contains(got.markers, tunnelclient.UpgradeHeader) {
		t.Errorf("local.example.com: the app saw %s, want it deleted by the edge", tunnelclient.UpgradeHeader)
	}
	if got.isUpgrade || control.isUpgrade {
		t.Errorf("local.example.com: an upgrade reached the app: %+v / %+v", got, control)
	}
}

// The tunnel proxies' own Rewrite scrubs both markers, whatever reached
// them: not every caller of a route's proxy passes Edge.ServeHTTP's delete
// first. Control: another header goes through.
func TestTunnelProxiesScrubTheMarkersInRewrite(t *testing.T) {
	hub := NewTunnelHub("tunnel.example.com", nil)
	for name, p := range map[string]*httputil.ReverseProxy{
		"fleetProxy":  fleetProxy("home", "box-1", false, hub, nil),
		"tunnelProxy": tunnelProxy("t1", hub),
	} {
		in := httptest.NewRequest("GET", "https://"+upHost+"/cable", nil)
		in.Header.Set(tunnelclient.UpgradeHeader, "websocket")
		in.Header.Set(tunnelclient.UpgradedHeader, "1")
		in.Header.Set("X-Other", "kept")
		pr := &httputil.ProxyRequest{In: in, Out: in.Clone(in.Context())}
		p.Rewrite(pr)
		for _, h := range []string{tunnelclient.UpgradeHeader, tunnelclient.UpgradedHeader} {
			if v, ok := pr.Out.Header[h]; ok {
				t.Errorf("%s: Rewrite left %s: %q", name, h, v)
			}
		}
		if pr.Out.Header.Get("X-Other") != "kept" {
			t.Errorf("%s: Rewrite dropped an ordinary header", name)
		}
	}
}

func TestLimitsInvariant(t *testing.T) {
	l := tunnelclient.DefaultLimits
	if !(tunnelUpgradeCap < int(l.MaxStreams)) {
		t.Errorf("tunnelUpgradeCap %d >= MaxStreams %d", tunnelUpgradeCap, l.MaxStreams)
	}
	if need := int64(tunnelUpgradeCap)*int64(l.StreamWindow) + tunnelclient.PlainHeadroom; int64(l.ConnWindow) < need {
		t.Errorf("ConnWindow %d < cap x StreamWindow + PlainHeadroom = %d", l.ConnWindow, need)
	}
	if tunnelUpgradeCap != 128 {
		t.Errorf("tunnelUpgradeCap = %d, want 128 (spec §4.8)", tunnelUpgradeCap)
	}
	if h := NewTunnelHub("tunnel.example.com", nil); h.upgradeCap != tunnelUpgradeCap {
		t.Errorf("NewTunnelHub's upgradeCap = %d, want tunnelUpgradeCap", h.upgradeCap)
	}
}
