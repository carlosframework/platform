package edge

// Task 4: edge fleet-route dispatch — the 1-2-3 binding/fallback/dark rule
// (task-4-brief.md):
//
//  1. Route.FleetBox != "" and channel "<fleet>/<FleetBox>" connected -> that
//     channel.
//  2. else any connected channel of the fleet -> that one (deterministic:
//     ConnectedOfFleet's sorted order, first entry).
//  3. else 503 with Retry-After: 2 (the fleet is dark).
//
// The bound/fallback cases need REAL h2 channels (a fake conn can't answer a
// distinguishable response), so this uses the same tunnelclient.Loop-backed
// fake remote host as tunnel_e2e_test.go rather than net.Pipe stand-ins.

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/tunnelclient"
	"golang.org/x/net/http2"
)

// namedHandler answers every request with name, so a test can tell which
// fake remote host actually served a proxied request.
func namedHandler(name string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(name))
	})
}

// fleetTestEdge builds an Edge + loopback server + armed hub over a registry
// carrying fleet "acme" with the given boxes (label -> token) and the one
// route, then wires fleet channel auth into the hub (Reload, same as
// production's Watch loop). Returns the server URL and the hub so a test can
// start fake remote hosts and wait on connection state.
func fleetTestEdge(t *testing.T, boxes map[string]string, rt registry.Route) (string, *TunnelHub) {
	t.Helper()
	return newFleetTestEdge(t, boxes, rt)
}

// fleetTestEdgeWith is fleetTestEdge with each box's token "tok-<label>" and
// opts applied to the Edge after its tunnels are enabled and before its
// first Reload, while nothing has been served (WithHAAdmission, say). A
// forward row (KindForward) is written with PutForward; the caller makes the
// process environment say this box is the hub when the row needs one.
func fleetTestEdgeWith(t *testing.T, boxes []string, rt registry.Route, opts ...RunOption) (string, *TunnelHub) {
	t.Helper()
	tokens := make(map[string]string, len(boxes))
	for _, label := range boxes {
		tokens[label] = "tok-" + label
	}
	return newFleetTestEdge(t, tokens, rt, opts...)
}

func newFleetTestEdge(t *testing.T, boxes map[string]string, rt registry.Route, opts ...RunOption) (string, *TunnelHub) {
	t.Helper()
	reg := openReg(t)
	if err := reg.UpsertFleet(registry.Fleet{Name: "acme", Account: "amadan", Bucket: "acme-data"}); err != nil {
		t.Fatalf("UpsertFleet: %v", err)
	}
	for label, token := range boxes {
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: "acme", Label: label, TokenHash: sha256Hex(token), Status: "active"}); err != nil {
			t.Fatalf("AddFleetBox(%s): %v", label, err)
		}
	}
	put := reg.Upsert
	if rt.IsForward() {
		put = reg.PutForward
	}
	if err := put(rt); err != nil {
		t.Fatalf("put route: %v", err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv := httptest.NewUnstartedServer(e)
	t.Cleanup(srv.Close)
	host, _, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	hub := NewTunnelHub(host, nil)
	e.EnableTunnels(hub)
	for _, opt := range opts {
		opt(e)
	}
	if err := e.Reload(); err != nil {
		t.Fatalf("Reload (wire fleet auth): %v", err)
	}
	srv.Start()
	return srv.URL, hub
}

// getHostFull is getHost (edge_test.go) but returns the whole response, so a
// test can also inspect headers (Retry-After).
func getHostFull(t *testing.T, edgeURL, host string) *http.Response {
	t.Helper()
	req, err := http.NewRequest("GET", edgeURL+"/", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Host = host
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s (host %s): %v", edgeURL, host, err)
	}
	return resp
}

// TestFleetRouteProxiesToBoundBox: rule 1 — a route bound (FleetBox) to a
// box whose channel is connected rides that exact channel. Bound to pi-2
// DELIBERATELY, not pi-1: ConnectedOfFleet sorts ascending, so with both
// connected the fallback rule (rule 2) would ALSO pick "acme/pi-1" — binding
// there would make rule 1 and rule 2 indistinguishable (both answer "pi-1"),
// and this test would stay green even with the entire rule-1 branch deleted
// from fleetChannelFor. Binding to pi-2 (which sorts LAST) means only rule 1
// can produce "pi-2" here — the fallback alone would answer "pi-1".
func TestFleetRouteProxiesToBoundBox(t *testing.T) {
	edgeURL, hub := fleetTestEdge(t, map[string]string{"pi-1": "tok1", "pi-2": "tok2"}, registry.Route{
		Host: "app.example", Kind: "instance", Status: "ready",
		Region: registry.PlacementTarget("acme"), FleetBox: "pi-2",
	})
	stop1 := startFakeRemoteHost(t, edgeURL, "acme/pi-1", "tok1", namedHandler("pi-1"))
	defer stop1()
	stop2 := startFakeRemoteHost(t, edgeURL, "acme/pi-2", "tok2", namedHandler("pi-2"))
	defer stop2()
	waitForTunnelState(t, hub, "acme/pi-1", "connected", e2eReconnectBound)
	waitForTunnelState(t, hub, "acme/pi-2", "connected", e2eReconnectBound)

	code, body := getHost(t, edgeURL, "app.example")
	if code != http.StatusOK || body != "pi-2" {
		t.Fatalf("got %d %q, want 200 %q (the bound box, which sorts LAST — a fallback-only implementation would answer pi-1 instead)", code, body, "pi-2")
	}
}

// TestFleetRouteFallsOverWhenBoundBoxIsDark: rule 2 — the bound box (pi-1)
// never connects at all; the only connected channel of the fleet (pi-2)
// serves the request instead of a 502/503.
func TestFleetRouteFallsOverWhenBoundBoxIsDark(t *testing.T) {
	edgeURL, hub := fleetTestEdge(t, map[string]string{"pi-1": "tok1", "pi-2": "tok2"}, registry.Route{
		Host: "app.example", Kind: "instance", Status: "ready",
		Region: registry.PlacementTarget("acme"), FleetBox: "pi-1",
	})
	// pi-1 is never dialed — bound but dark.
	stop2 := startFakeRemoteHost(t, edgeURL, "acme/pi-2", "tok2", namedHandler("pi-2"))
	defer stop2()
	waitForTunnelState(t, hub, "acme/pi-2", "connected", e2eReconnectBound)

	if hub.State("acme/pi-1") == "connected" {
		t.Fatal("test setup: pi-1 must not be connected for this case")
	}
	code, body := getHost(t, edgeURL, "app.example")
	if code != http.StatusOK || body != "pi-2" {
		t.Fatalf("got %d %q, want 200 %q (fallover to the only connected box)", code, body, "pi-2")
	}
}

// TestFleetRouteDarkFleetAnswers503: rule 3 — no channel of the fleet is
// connected at all (bound or otherwise): a clean 503 + Retry-After: 2, not
// the tunnel path's 502.
func TestFleetRouteDarkFleetAnswers503(t *testing.T) {
	edgeURL, _ := fleetTestEdge(t, map[string]string{"pi-1": "tok1"}, registry.Route{
		Host: "app.example", Kind: "instance", Status: "ready",
		Region: registry.PlacementTarget("acme"), FleetBox: "pi-1",
	})
	// Nothing ever dials in.
	resp := getHostFull(t, edgeURL, "app.example")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != "2" {
		t.Fatalf("Retry-After = %q, want %q", got, "2")
	}
}

// TestFleetRouteWithNoBoundBoxUsesFallback: FleetBox can legitimately be ""
// (placement wants a fleet but no box has been assigned yet) — that must
// skip straight to the fallback rule rather than erroring on an empty bound
// channel name.
func TestFleetRouteWithNoBoundBoxUsesFallback(t *testing.T) {
	edgeURL, hub := fleetTestEdge(t, map[string]string{"pi-1": "tok1"}, registry.Route{
		Host: "app.example", Kind: "instance", Status: "ready",
		Region: registry.PlacementTarget("acme"), FleetBox: "",
	})
	stop1 := startFakeRemoteHost(t, edgeURL, "acme/pi-1", "tok1", namedHandler("pi-1"))
	defer stop1()
	waitForTunnelState(t, hub, "acme/pi-1", "connected", e2eReconnectBound)

	code, body := getHost(t, edgeURL, "app.example")
	if code != http.StatusOK || body != "pi-1" {
		t.Fatalf("got %d %q, want 200 %q", code, body, "pi-1")
	}
}

// TestExplicitTunnelPrecedesFleetPlacement: a route can carry both an
// explicit Tunnel binding and a fleet Region ("carlos route -tunnel" doesn't
// clear Region, mirroring the existing Tunnel-vs-Socket/Addr precedence) —
// the explicit Tunnel wins, per the brief's "Explicit rt.Tunnel keeps
// precedence (legacy/tito path unchanged)".
func TestExplicitTunnelPrecedesFleetPlacement(t *testing.T) {
	reg := openReg(t)
	if err := reg.UpsertFleet(registry.Fleet{Name: "acme", Account: "amadan", Bucket: "acme-data"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: "acme", Label: "pi-1", TokenHash: sha256Hex("tok1"), Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "app.example", Kind: "instance", Status: "ready",
		Region: registry.PlacementTarget("acme"), FleetBox: "pi-1",
		Tunnel: "legacy-box",
	}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e)
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	hub := NewTunnelHub(u.Hostname(), map[string]string{"legacy-box": "sekrit"})
	e.EnableTunnels(hub)
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	stop := startFakeRemoteHost(t, srv.URL, "legacy-box", "sekrit", namedHandler("legacy"))
	defer stop()
	waitForTunnelState(t, hub, "legacy-box", "connected", e2eReconnectBound)
	// The fleet channel (acme/pi-1) is never dialed at all — if the fleet
	// path were somehow taken, this would 503, not serve "legacy".
	code, body := getHost(t, srv.URL, "app.example")
	if code != http.StatusOK || body != "legacy" {
		t.Fatalf("got %d %q, want 200 %q (explicit Tunnel must win over fleet placement)", code, body, "legacy")
	}
}

// TestNonFleetRoutesUntouchedByFleetDispatch: an ordinary Addr-backed route
// with no fleet placement at all (Region == "") must be completely unaffected
// by the new dispatch case — same behavior as before Task 4.
func TestNonFleetRoutesUntouchedByFleetDispatch(t *testing.T) {
	backend, _ := hostEchoBackend(t, "plain backend")
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{
		Host: "plain.example", Kind: "service", Status: "ready",
		Addr: backend.Listener.Addr().String(),
	}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e)
	defer srv.Close()
	code, body := getHost(t, srv.URL, "plain.example")
	if code != http.StatusOK || body != "plain backend" {
		t.Fatalf("got %d %q, want 200 %q", code, body, "plain backend")
	}
}

// TestFleetRouteIsNeverActivatorManaged mirrors
// TestTunnelRouteIsNeverActivatorManaged (tunnel_test.go) for the fleet
// dispatch case: a fleet-placed, Hibernate:true route must never be
// activator-managed on THIS box — whichever box ends up serving it wakes its
// OWN local instance, so a platform-side wake here would start a second copy
// beside it. Today this rests on viaTunnel being set for the fleet case too
// (edge.go); this test is the regression pin so a future reorder or refactor
// of that switch can't silently drop it — the exclusion would otherwise only
// be caught by the tunnel-specific test above, which a fleet-only regression
// wouldn't touch at all.
func TestFleetRouteIsNeverActivatorManaged(t *testing.T) {
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{
		Host: "fleet-hib.example", Kind: "instance", Status: "ready",
		Region: registry.PlacementTarget("acme"), FleetBox: "pi-1", Hibernate: true,
	}); err != nil {
		t.Fatal(err)
	}
	act := &fakeActivator{}
	e, err := New(reg, act)
	if err != nil {
		t.Fatal(err)
	}
	e.EnableTunnels(NewTunnelHub("tunnel.test", nil))
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if last := act.retired[len(act.retired)-1]; last["fleet-hib.example"] {
		t.Fatalf("fleet-served host kept in the activator's managed set: %v", last)
	}
	req := httptest.NewRequest("GET", "http://fleet-hib.example/", nil)
	req.Host = "fleet-hib.example"
	e.ServeHTTP(httptest.NewRecorder(), req)
	if act.served != 0 {
		t.Fatalf("activator woke a local process for a fleet-served host (%d call(s))", act.served)
	}
}

// TestConnectedOfFleetSortedAndFiltered pins ConnectedOfFleet directly: only
// names under "<fleet>/" come back, sorted, and a same-prefixed different
// fleet ("acme2") is never mistaken for a member of "acme".
func TestConnectedOfFleetSortedAndFiltered(t *testing.T) {
	hub := NewTunnelHub("tunnel.test", nil)
	for _, name := range []string{"acme/pi-2", "acme/pi-1", "acme2/pi-1", "other/pi-1"} {
		c1, c2 := net.Pipe()
		t.Cleanup(func() { c2.Close() })
		hub.mu.Lock()
		hub.conns[name] = &tunnelConn{raw: c1}
		hub.mu.Unlock()
	}
	got := hub.ConnectedOfFleet("acme")
	want := []string{"acme/pi-1", "acme/pi-2"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("ConnectedOfFleet(acme) = %v, want %v", got, want)
	}
}

// forwardFleetEdge is the hub for managed fleets 1b's rule 3: fleet pi
// (owned by fwdOwner) with active boxes pi-1 and pi-2, and one forward row
// for shop.example.com written by PutForward with label ("" = unlabelled),
// then bound to bind by SetFleetBoxIf when bind is not "". The process
// environment says this box is the hub, as forwardHubAndBox arranges.
func forwardFleetEdge(t *testing.T, label, bind string) (string, *TunnelHub) {
	t.Helper()
	reg := openReg(t)
	if err := reg.UpsertFleet(registry.Fleet{Name: "pi", Account: fwdOwner, Bucket: "pi-data"}); err != nil {
		t.Fatal(err)
	}
	for box, token := range map[string]string{"pi-1": "tok1", "pi-2": "tok2"} {
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: "pi", Label: box, TokenHash: sha256Hex(token), Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
	rt := forwardRow("shop.example.com", "pi", fwdOwner)
	rt.FleetLabel = label
	if err := reg.PutForward(rt); err != nil {
		t.Fatal(err)
	}
	if bind != "" {
		if changed, err := reg.SetFleetBoxIf(rt.Host, "pi", bind); err != nil || !changed {
			t.Fatalf("SetFleetBoxIf(%s) = %v, %v; want the row bound", bind, changed, err)
		}
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CARLOS_TUNNEL_HOST", u.Hostname())
	t.Setenv("CARLOS_FLEET", "")
	hub := NewTunnelHub(u.Hostname(), nil)
	e.EnableTunnels(hub)
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if !e.Allowed("shop.example.com") {
		t.Fatal("fixture: the hub does not serve the forward row")
	}
	return srv.URL, hub
}

// TestLabelledForwardDoesNotFallBack (managed fleets 1b, rule 3): a forward
// row labelled pi-2 goes only to pi-2. With only pi-1 connected the hub
// answers 503 with Retry-After, never pi-1: pi-1 does not run the instance,
// and a fallback there would start a second copy.
func TestLabelledForwardDoesNotFallBack(t *testing.T) {
	edgeURL, hub := forwardFleetEdge(t, "pi-2", "")
	stop1 := startFakeRemoteHost(t, edgeURL, "pi/pi-1", "tok1", namedHandler("pi-1"))
	defer stop1()
	waitForTunnelState(t, hub, "pi/pi-1", "connected", e2eReconnectBound)
	if hub.State("pi/pi-2") == "connected" {
		t.Fatal("test setup: pi-2 must not be connected")
	}
	resp := getHostFull(t, edgeURL, "shop.example.com")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503 (no fallback to pi-1 for a labelled row)", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != "2" {
		t.Fatalf("Retry-After = %q, want %q", got, "2")
	}

	stop2 := startFakeRemoteHost(t, edgeURL, "pi/pi-2", "tok2", namedHandler("pi-2"))
	defer stop2()
	waitForTunnelState(t, hub, "pi/pi-2", "connected", e2eReconnectBound)
	if code, body := getHost(t, edgeURL, "shop.example.com"); code != http.StatusOK || body != "pi-2" {
		t.Fatalf("with pi-2 connected: got %d %q, want 200 pi-2", code, body)
	}
}

// TestUnlabelledForwardStillFallsBack: an unlabelled forward row keeps
// today's rule. Bound to pi-2 by a binding, with only pi-1 connected, the
// hub falls back to pi-1.
func TestUnlabelledForwardStillFallsBack(t *testing.T) {
	edgeURL, hub := forwardFleetEdge(t, "", "pi-2")
	stop1 := startFakeRemoteHost(t, edgeURL, "pi/pi-1", "tok1", namedHandler("pi-1"))
	defer stop1()
	waitForTunnelState(t, hub, "pi/pi-1", "connected", e2eReconnectBound)
	if code, body := getHost(t, edgeURL, "shop.example.com"); code != http.StatusOK || body != "pi-1" {
		t.Fatalf("got %d %q, want 200 pi-1 (fallback for an unlabelled row)", code, body)
	}
}

// TestFleetChannelForAuthoritative: the pick itself. Authoritative names
// only the label's channel; not authoritative keeps the bound-then-first
// fallback.
func TestFleetChannelForAuthoritative(t *testing.T) {
	edgeURL, hub := forwardFleetEdge(t, "", "")
	stop1 := startFakeRemoteHost(t, edgeURL, "pi/pi-1", "tok1", namedHandler("pi-1"))
	defer stop1()
	waitForTunnelState(t, hub, "pi/pi-1", "connected", e2eReconnectBound)
	for _, c := range []struct {
		box  string
		auth bool
		want string
	}{
		{"pi-2", true, ""},
		{"pi-1", true, "pi/pi-1"},
		{"pi-2", false, "pi/pi-1"},
		{"", false, "pi/pi-1"},
		{"", true, ""},
	} {
		if got := fleetChannelFor("pi", c.box, c.auth, hub); got != c.want {
			t.Errorf("fleetChannelFor(pi, %q, %v) = %q, want %q", c.box, c.auth, got, c.want)
		}
	}
}

// servingConn is a live channel for name with no hub dial: a real h2
// ClientConn over a pipe whose far end serves h, so serving() sees a
// connection that can take a stream. It is not registered on any hub.
func servingConn(t *testing.T, h http.Handler) *tunnelConn {
	t.Helper()
	a, b := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		tunnelclient.ServeWith(b, tunnelclient.Mark(h), tunnelclient.DefaultLimits)
	}()
	wire := &tunnelWire{Conn: a, closed: make(chan struct{})}
	//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
	cc, err := (&http2.Transport{}).NewClientConn(wire)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cc.Close()
		b.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("h2 fixture did not stop")
		}
	})
	return &tunnelConn{raw: wire, cc: cc, closed: wire.closed}
}

// publishForTest registers tc as name's live connection.
func (h *TunnelHub) publishForTest(name string, tc *tunnelConn) {
	h.mu.Lock()
	h.nextGeneration++
	tc.generation = h.nextGeneration
	h.conns[name] = tc
	h.mu.Unlock()
}

// TestFleetChannelForSkipsHeld (managed fleets 2c-lite Task 1, review focus
// 1): the unlabelled fallback skips a held channel. box-10 sorts before
// box-2, so a joining box-10 would otherwise take every unlabelled request;
// a fleet whose only connected boxes are held is dark (503, unchanged
// body); with no held set the fallback is today's; a bound label and the
// authoritative rule are unchanged; a BYO fleet is never held.
func TestFleetChannelForSkipsHeld(t *testing.T) {
	ok := namedHandler("ok")
	auth := map[string]string{"shop/box-1": sha256Hex("1"), "shop/box-2": sha256Hex("2"), "shop/box-10": sha256Hex("10")}
	for _, c := range []struct {
		name          string
		connected     []string
		held          map[string]int64 // nil: SetFleetAuth never called
		box           string
		authoritative bool
		want          string
	}{
		{"joining box-10 skipped", []string{"shop/box-10", "shop/box-2"}, map[string]int64{"shop/box-10": 1}, "", false, "shop/box-2"},
		{"only held connected is dark", []string{"shop/box-1"}, map[string]int64{"shop/box-1": 1}, "", false, ""},
		{"no held set: first connected", []string{"shop/box-10", "shop/box-2"}, nil, "", false, "shop/box-10"},
		{"bound held label", []string{"shop/box-1", "shop/box-2"}, map[string]int64{"shop/box-1": 1}, "box-1", false, "shop/box-1"},
		{"bound held label, authoritative", []string{"shop/box-1", "shop/box-2"}, map[string]int64{"shop/box-1": 1}, "box-1", true, "shop/box-1"},
		{"authoritative bound dark", []string{"shop/box-2"}, map[string]int64{}, "box-1", true, ""},
		{"bound dark falls back past held", []string{"shop/box-10", "shop/box-2"}, map[string]int64{"shop/box-10": 1}, "box-1", false, "shop/box-2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			hub := NewTunnelHub("tunnel.test", nil)
			if c.held != nil {
				hub.SetFleetAuth(auth, c.held)
			}
			for _, n := range c.connected {
				hub.publishForTest(n, servingConn(t, ok))
			}
			if got := fleetChannelFor("shop", c.box, c.authoritative, hub); got != c.want {
				t.Fatalf("fleetChannelFor(shop, %q, %v) = %q, want %q", c.box, c.authoritative, got, c.want)
			}
			if c.want != "" || c.authoritative {
				return
			}
			// Dark through fleetProxy: the dark fleet's 503, body unchanged.
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "https://shop.example.com/", nil)
			fleetProxy("shop", c.box, false, hub, nil).ServeHTTP(w, r)
			if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "2" || strings.TrimSpace(w.Body.String()) != "fleet unreachable: no connected box" {
				t.Fatalf("held-only fleet: %d %q %q", w.Code, w.Header().Get("Retry-After"), w.Body)
			}
		})
	}
	t.Run("BYO drained box is never held", func(t *testing.T) {
		reg := openReg(t)
		if err := reg.UpsertFleet(registry.Fleet{Name: "own", Account: "owner", Bucket: "own-data"}); err != nil {
			t.Fatal(err)
		}
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: "own", Label: "pi-1", TokenHash: sha256Hex("p"), Status: "active"}); err != nil {
			t.Fatal(err)
		}
		if _, err := reg.SetFleetBoxDraining("own", "pi-1", 10); err != nil {
			t.Fatal(err)
		}
		held, err := reg.FleetChannelsHeld()
		if err != nil {
			t.Fatal(err)
		}
		hub := NewTunnelHub("tunnel.test", nil)
		hub.SetFleetAuth(map[string]string{"own/pi-1": sha256Hex("p")}, held)
		hub.publishForTest("own/pi-1", servingConn(t, ok))
		if got := fleetChannelFor("own", "", false, hub); got != "own/pi-1" || hub.isHeld("own/pi-1") {
			t.Fatalf("BYO drained box: %q held %v", got, hub.isHeld("own/pi-1"))
		}
	})
}

// blockingClose is a raw conn whose Close waits for release: a slow close
// of a removed channel.
type blockingClose struct {
	net.Conn
	release chan struct{}
}

func (b *blockingClose) Close() error { <-b.release; return b.Conn.Close() }

// TestTunnelHubAuthHeldAtomic (Astra r1 #4): a joining box's credential and
// its held mark become visible together. While SetFleetAuth installs
// box-10's token and its hold, a racing "authorise box-10's connection,
// then pick an unlabelled channel" never picks box-10 (which sorts first);
// and a slow close of a removed channel does not delay the held set.
func TestTunnelHubAuthHeldAtomic(t *testing.T) {
	ok := namedHandler("ok")
	for round := 0; round < 50; round++ {
		hub := NewTunnelHub("tunnel.test", nil)
		a, b := net.Pipe()
		t.Cleanup(func() { b.Close() })
		slow := &blockingClose{Conn: a, release: make(chan struct{})}
		hub.SetFleetAuth(map[string]string{"shop/box-2": sha256Hex("2"), "shop/old": sha256Hex("o")}, map[string]int64{})
		hub.publishForTest("shop/box-2", servingConn(t, ok))
		hub.publishForTest("shop/old", &tunnelConn{raw: slow, closed: make(chan struct{})})
		joining := servingConn(t, ok)

		done := make(chan struct{})
		go func() {
			defer close(done)
			hub.SetFleetAuth(map[string]string{"shop/box-2": sha256Hex("2"), "shop/box-10": sha256Hex("10")}, map[string]int64{"shop/box-10": 7})
		}()
		var wg sync.WaitGroup
		var picked string
		wg.Add(1)
		go func() {
			defer wg.Done()
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				hub.mu.Lock()
				if _, ok := hub.verifyDynamicLocked("shop/box-10", "10"); ok {
					hub.conns["shop/box-10"] = joining
				}
				hub.mu.Unlock()
				if got := fleetChannelFor("shop", "", false, hub); got == "shop/box-10" {
					picked = got
					return
				}
				if hub.isHeld("shop/box-10") && hub.channel("shop/box-10") != nil {
					return
				}
			}
		}()
		wg.Wait()
		if picked != "" {
			t.Fatalf("round %d: an unlabelled request picked the joining box-10", round)
		}
		// The removed channel's close is still blocked: the held set is
		// already in.
		if !hub.isHeld("shop/box-10") {
			t.Fatalf("round %d: the held set waited on a slow close", round)
		}
		select {
		case <-done:
			t.Fatalf("round %d: SetFleetAuth returned before the removed channel closed", round)
		default:
		}
		close(slow.release)
		<-done
	}
}
