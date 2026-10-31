package edge

// Tunnel WebSockets (#471) Task 5: the hub's marker is on. An admitted
// upgrade to a fleet app crosses the tunnel and answers the app's 101; the
// transport refuses an upgrade with no admission, to a box without the
// capability, past the channel's cap, or whose tenancy went stale, and
// gives the channel's slot back when the request ends however it ended.
//
// The scenes are policyScene and forwardHubAndBox (fleetforward_test.go):
// a real hub Edge and a real box Edge, the box dialled in by the real
// tunnelclient loop. Accounts: fwdOwner ("bah") owns fleets home and away;
// fwdOther ("baj") is the second account.

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// twsBusyText is TWS-C03, the 503 body when a box's channel is at its cap,
// as http.Error writes it (with its newline).
const twsBusyText = "Too many open connections to this app's box. Try again shortly.\n"

// rawUpgrade sends one WebSocket handshake for host to the hub on a raw
// connection, with the Connection header written as connLines (one line
// each), and returns the connection, its reader and the answer, with the
// body read when it is not a 101. It reports errors rather than failing the
// test, so a goroutine may call it.
func rawUpgrade(hubURL, host string, connLines ...string) (net.Conn, *bufio.Reader, *http.Response, string, error) {
	if len(connLines) == 0 {
		connLines = []string{"Upgrade"}
	}
	c, err := net.Dial("tcp", strings.TrimPrefix(hubURL, "http://"))
	if err != nil {
		return nil, nil, nil, "", err
	}
	c.SetDeadline(time.Now().Add(10 * time.Second))
	var b strings.Builder
	fmt.Fprintf(&b, "GET /socket HTTP/1.1\r\nHost: %s\r\n", host)
	for _, l := range connLines {
		fmt.Fprintf(&b, "Connection: %s\r\n", l)
	}
	b.WriteString("Upgrade: websocket\r\n\r\n")
	if _, err := io.WriteString(c, b.String()); err != nil {
		c.Close()
		return nil, nil, nil, "", err
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		c.Close()
		return nil, nil, nil, "", err
	}
	body := ""
	if resp.StatusCode != http.StatusSwitchingProtocols {
		bb, _ := io.ReadAll(resp.Body)
		body = string(bb)
	}
	return c, br, resp, body, nil
}

// echoes checks the socket on c carries msg to the app and its echo back.
func echoes(t *testing.T, c net.Conn, br *bufio.Reader, msg string) {
	t.Helper()
	if _, err := io.WriteString(c, msg+"\n"); err != nil {
		t.Fatalf("write %q: %v", msg, err)
	}
	line, err := br.ReadString('\n')
	if err != nil || line != "echo:"+msg+"\n" {
		t.Fatalf("read %q, %v; want the app's echo of %q", line, err, msg)
	}
}

// waitOpen waits up to 2 s for the registry's count on tc to be want (no
// entry for 0).
func waitOpen(t *testing.T, e *Edge, tc *tunnelConn, want int, what string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		n, ok := openCount(e, tc)
		if n == want && ok == (want != 0) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: the channel's open count is %d (entry %v) after 2 s, want %d", what, n, ok, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// wantCause waits up to 2 s for the sink to hold a record for status with
// cause: the request's noted cause, as the edge files it.
func wantCause(t *testing.T, sink *memErrSink, status int, cause string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		for _, r := range sink.snap() {
			if r.Status == status && r.Cause == cause {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %d with cause %q was filed within 2 s; filed: %+v", status, cause, sink.snap())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestForwardUpgradeAnswers101(t *testing.T) {
	hubURL, _, _, app := policyScene(t)
	c, br, resp, body := polUpgrade(t, hubURL)
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("handshake: %d %q, want the app's 101", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Upgrade"); !strings.EqualFold(got, "websocket") {
		t.Fatalf("101 Upgrade %q, want websocket", got)
	}
	echoes(t, c, br, "hello")
	echoes(t, c, br, "and again")
	if _, ups := app.counts(); ups != 1 {
		t.Fatalf("the app saw %d upgrades, want 1", ups)
	}
}

// Review Focus 2: a browser that sends Connection on two lines is admitted
// through the upgrade branch (the hub counted its socket) and gets the 101,
// rather than reaching the box as a plain GET.
func TestUpgradeOnASecondConnectionLine(t *testing.T) {
	hubURL, hub, _, app := policyScene(t)
	tc := hub.tunnels.channel("home/box-1")
	if tc == nil {
		t.Fatal("home/box-1 has no channel connection")
	}
	c, br, resp, body, err := rawUpgrade(hubURL, polHost, "keep-alive", "Upgrade")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("handshake with two Connection lines: %d %q, want the app's 101", resp.StatusCode, body)
	}
	if n, ok := openCount(hub, tc); n != 1 || !ok {
		t.Fatalf("with the socket open the channel's open count is %d (entry %v), want 1", n, ok)
	}
	echoes(t, c, br, "two lines")
	if gets, ups := app.counts(); ups != 1 || gets != 0 {
		t.Fatalf("the app saw %d upgrades and %d GETs, want 1 and 0", ups, gets)
	}
}

// An upgrade that never came through the upgrade branch carries no
// admission, and the transport refuses it before anything reaches the box.
// Control: the same call with the admission the branch writes gets the
// app's 101, and closing its body gives the channel's slot back.
func TestUpgradeWithoutAdmissionIsRefused(t *testing.T) {
	_, hub, _, app := policyScene(t)
	tc := hub.tunnels.channel("home/box-1")
	rt := hub.tunnels.transportFor("home/box-1")

	if _, err := rt.RoundTrip(wsRequest()); !errors.Is(err, errNoAdmission) {
		t.Fatalf("an upgrade with no admission: %v, want errNoAdmission", err)
	}
	if _, ups := app.counts(); ups != 0 {
		t.Fatalf("the app saw %d upgrades, want 0", ups)
	}
	if n, ok := openCount(hub, tc); ok || n != 0 {
		t.Fatalf("after the refusal the open count is %d (entry %v), want none", n, ok)
	}

	ten, ok := tenancyAt(hub, polHost)
	if !ok || ten.Arm != ArmForward {
		t.Fatalf("%s served %v with tenancy %+v, want the forward arm", polHost, ok, ten)
	}
	req := wsRequest()
	req = req.WithContext(withUpgradeAdmission(req.Context(), upgradeAdmission{Host: polHost, Path: "/cable", Tenancy: ten}))
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("an admitted upgrade: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("an admitted upgrade: %d, want 101", resp.StatusCode)
	}
	if _, ok := resp.Body.(io.ReadWriteCloser); !ok {
		t.Fatalf("the 101's body is %T, want an io.ReadWriteCloser for the proxy", resp.Body)
	}
	if _, ok := resp.Body.(interface{ CloseWrite() error }); !ok {
		t.Fatalf("the 101's body is %T, want CloseWrite kept for the proxy's half-close", resp.Body)
	}
	if n, ok := openCount(hub, tc); n != 1 || !ok {
		t.Fatalf("with the socket open the count is %d (entry %v), want 1", n, ok)
	}
	resp.Body.Close()
	if n, ok := openCount(hub, tc); ok || n != 0 {
		t.Fatalf("after the body's Close the count is %d (entry %v), want none", n, ok)
	}
	if _, ups := app.counts(); ups != 1 {
		t.Fatalf("the app saw %d upgrades, want 1", ups)
	}
}

// An old box (no Carlos-Tunnel-Caps on its registration, no shim) keeps
// today's 502 for an upgrade, now with its own cause. Control: a plain GET
// to the same box answers.
func TestOldBoxKeepsThe502(t *testing.T) {
	const oldHost = "old.example.com"
	app := &polBackend{closed: make(chan struct{}, 8)}
	appAddr := startPolBackend(t, app)
	hubURL, hub, box := forwardHubAndBox(t,
		[]registry.Route{forwardRow(oldHost, "away", fwdOwner)},
		[]registry.Route{{Host: oldHost, Kind: "instance", Status: "ready", Addr: appAddr, Account: fwdOwner, App: "shop"}},
		nil)
	sink := &memErrSink{}
	hub.EnableErrors(sink)

	// away/box-2 registers by hand without the capability and serves the
	// box Edge with no shim, as a release before #471 does.
	u, err := url.Parse(hubURL)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	req := tunnelReq("away/box-2", fwdBox2Tok)
	req.Host = hub.tunnels.Host()
	if err := req.Write(conn); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("registration = %v, %v; want 101", resp, err)
	}
	// The hub writes the h2 preface straight after the 101, so br may
	// already hold it: the box serves what br over-read first.
	go tunnelclient.ServeWith(&readerConn{Conn: conn, r: io.MultiReader(br, conn)}, box, tunnelclient.DefaultLimits)
	waitForTunnelState(t, hub.tunnels, "away/box-2", "connected", e2eReconnectBound)
	if tc := hub.tunnels.channel("away/box-2"); tc == nil || tc.caps != "" {
		t.Fatalf("away/box-2 = %+v, want a channel with no caps", tc)
	}

	c, _, uresp, body, err := rawUpgrade(hubURL, oldHost)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if uresp.StatusCode != http.StatusBadGateway {
		t.Fatalf("an upgrade to the old box: %d %q, want 502", uresp.StatusCode, body)
	}
	wantCause(t, sink, http.StatusBadGateway, "tunnel_upgrade_unsupported")
	if gets, ups := app.counts(); gets != 0 || ups != 0 {
		t.Fatalf("the app saw %d GETs and %d upgrades, want none", gets, ups)
	}
	gresp, b := fwdDo(t, hubURL, "GET", oldHost, "/", "", nil)
	if gresp.StatusCode != http.StatusOK || string(b) != "ok" {
		t.Fatalf("a plain GET to the old box: %d %q, want the app's 200", gresp.StatusCode, b)
	}
}

// The per-channel cap (spec §4.8), lowered to 2 on this hub: two sockets
// open, the third handshake is 503 with Retry-After 5 and TWS-C03, plain
// requests still flow, and closing one socket admits a new handshake.
func TestCapAnswers503(t *testing.T) {
	hubURL, hub, _, _ := policySceneRates(t, polWideRate, polWideRate)
	hub.tunnels.upgradeCap = 2
	sink := &memErrSink{}
	hub.EnableErrors(sink)
	tc := hub.tunnels.channel("home/box-1")

	var conns []net.Conn
	for i := 1; i <= 2; i++ {
		c, br, resp, body := polUpgrade(t, hubURL)
		if resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("socket %d: %d %q, want 101", i, resp.StatusCode, body)
		}
		echoes(t, c, br, fmt.Sprintf("socket %d", i))
		conns = append(conns, c)
	}
	_, _, resp, body := polUpgrade(t, hubURL)
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "5" || body != twsBusyText {
		t.Fatalf("the third handshake: %d, Retry-After %q, body %q; want 503, 5 and TWS-C03", resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
	wantCause(t, sink, http.StatusServiceUnavailable, "tunnel_busy")
	if gresp, b := fwdDo(t, hubURL, "GET", polHost, "/", "", nil); gresp.StatusCode != http.StatusOK || string(b) != "ok" {
		t.Fatalf("a plain GET with both sockets open: %d %q, want 200", gresp.StatusCode, b)
	}

	conns[0].Close()
	waitOpen(t, hub, tc, 1, "after one socket closed")
	c, br, resp, body := polUpgrade(t, hubURL)
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("a handshake after one socket closed: %d %q, want 101", resp.StatusCode, body)
	}
	echoes(t, c, br, "socket 3")
}

// hungApp accepts TCP connections and never answers on them, like an app
// still booting.
func hungApp(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var held []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			c.Close()
		}
	})
	return ln.Addr().String()
}

// Review Focus 1: the box's app never answers the handshake. While the
// client waits the hub holds one reservation; when the client gives up the
// request ends and the slot comes back within 2 s, and the box's other
// traffic keeps flowing.
func TestHungHandshakeReleasesAtRequestEnd(t *testing.T) {
	const hungHost = "hung.example.com"
	app := &polBackend{closed: make(chan struct{}, 8)}
	appAddr := startPolBackend(t, app)
	hubURL, hub, _ := forwardHubAndBox(t,
		[]registry.Route{forwardRow(hungHost, "home", fwdOwner), forwardRow(polHost, "home", fwdOwner)},
		[]registry.Route{
			{Host: hungHost, Kind: "instance", Status: "ready", Addr: hungApp(t), Account: fwdOwner, App: "hung"},
			{Host: polHost, Kind: "instance", Status: "ready", Addr: appAddr, Account: fwdOwner, App: "shop"},
		}, nil)
	tc := hub.tunnels.channel("home/box-1")

	type answer struct {
		resp *http.Response
		err  error
	}
	c, err := net.Dial("tcp", strings.TrimPrefix(hubURL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "GET /socket HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", hungHost)
	got := make(chan answer, 1)
	c.SetReadDeadline(time.Now().Add(time.Second))
	go func() {
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		got <- answer{resp, err}
	}()
	waitOpen(t, hub, tc, 1, "while the handshake hangs")
	a := <-got
	var ne net.Error
	if a.err == nil || !errors.As(a.err, &ne) || !ne.Timeout() {
		t.Fatalf("the hung handshake: %+v, want no answer within 1 s", a)
	}
	c.Close() // the client gives up

	waitOpen(t, hub, tc, 0, "after the client gave up")
	if resp, b := fwdDo(t, hubURL, "GET", polHost, "/", "", nil); resp.StatusCode != http.StatusOK || string(b) != "ok" {
		t.Fatalf("a plain GET to another host on the box: %d %q, want 200", resp.StatusCode, b)
	}
}

// A TunnelHub used without EnableTunnels (P2-3) has no edge, and so no
// registry to reserve in: it refuses an upgrade with errNoAdmission, with
// or without an admission on the request, and does not panic. Control: a
// plain request on the same capable channel answers.
func TestHubWithoutEdgeRefusesUpgrades(t *testing.T) {
	th := NewTunnelHub("tunnel.example.com", map[string]string{"t1": fwdT1Tok})
	srv := httptest.NewServer(th)
	t.Cleanup(srv.Close)
	app := &polBackend{closed: make(chan struct{}, 8)}
	stop := startFakeRemoteHost(t, srv.URL, "t1", fwdT1Tok, app)
	t.Cleanup(stop)
	waitForTunnelState(t, th, "t1", "connected", e2eReconnectBound)
	if tc := th.channel("t1"); tc == nil || tc.caps != tunnelclient.CapUpgrade {
		t.Fatalf("t1 = %+v, want a channel with the capability", tc)
	}

	rt := th.transportFor("t1")
	roundTrip := func(req *http.Request) (resp *http.Response, err error) {
		defer func() {
			if p := recover(); p != nil {
				t.Fatalf("RoundTrip panicked: %v", p)
			}
		}()
		return rt.RoundTrip(req)
	}
	if _, err := roundTrip(wsRequest()); !errors.Is(err, errNoAdmission) {
		t.Fatalf("an upgrade with no admission: %v, want errNoAdmission", err)
	}
	req := wsRequest()
	req = req.WithContext(withUpgradeAdmission(req.Context(), upgradeAdmission{Host: polHost, Path: "/cable", Tenancy: upTenancy}))
	if _, err := roundTrip(req); !errors.Is(err, errNoAdmission) {
		t.Fatalf("an upgrade with an admission on a hub with no edge: %v, want errNoAdmission", err)
	}
	if _, ups := app.counts(); ups != 0 {
		t.Fatalf("the app saw %d upgrades, want 0", ups)
	}

	plain, err := http.NewRequest("GET", "https://"+polHost+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := roundTrip(plain)
	if err != nil {
		t.Fatalf("a plain request: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(b) != "ok" {
		t.Fatalf("a plain request: %d %q, want the app's 200", resp.StatusCode, b)
	}
}

// An admission the hub's branch wrote on a map that a Reload then revoked
// (the fleet's owner changed) is refused when the transport reserves: 502
// with cause tunnel, and the app never sees the handshake. The pause is
// reserveUpgrade's beforeReserve seam. Control: the same schedule with a
// Reload that revokes nothing answers the app's 101.
func TestStaleAdmissionIsRefused(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		t.Run(map[bool]string{false: "control", true: "revoked"}[revoke], func(t *testing.T) {
			hubURL, hub, _, app := policyScene(t)
			sink := &memErrSink{}
			hub.EnableErrors(sink)
			paused, resume := make(chan struct{}), make(chan struct{})
			// unblock lets the paused handshake go, once: below, and on
			// every early exit (a failed Reload), so its handler never
			// stays blocked on resume after the test returns.
			var unblockOnce sync.Once
			unblock := func() { unblockOnce.Do(func() { close(resume) }) }
			defer unblock()
			var once sync.Once
			hub.open.beforeReserve = func() {
				once.Do(func() {
					close(paused)
					<-resume
				})
			}
			type answer struct {
				c    net.Conn
				resp *http.Response
				body string
				err  error
			}
			got := make(chan answer, 1)
			go func() {
				c, _, resp, body, err := rawUpgrade(hubURL, polHost)
				got <- answer{c, resp, body, err}
			}()
			select {
			case <-paused:
			case <-time.After(5 * time.Second):
				t.Fatal("the handshake did not reach the reservation within 5 s")
			}
			if revoke {
				setFleetOwner(t, hub, "home", fwdOther)
			}
			if err := hub.Reload(); err != nil {
				t.Fatal(err)
			}
			unblock()
			var a answer
			select {
			case a = <-got:
			case <-time.After(5 * time.Second):
				t.Fatal("no answer within 5 s of resuming")
			}
			if a.err != nil {
				t.Fatal(a.err)
			}
			defer a.c.Close()
			_, ups := app.counts()
			if !revoke {
				if a.resp.StatusCode != http.StatusSwitchingProtocols || ups != 1 {
					t.Fatalf("control: %d %q, the app saw %d upgrades; want 101 and 1", a.resp.StatusCode, a.body, ups)
				}
				return
			}
			if a.resp.StatusCode != http.StatusBadGateway {
				t.Fatalf("after the revoking Reload: %d %q, want 502", a.resp.StatusCode, a.body)
			}
			wantCause(t, sink, http.StatusBadGateway, apperr.CauseTunnel)
			if ups != 0 {
				t.Fatalf("the app saw %d upgrades, want 0", ups)
			}
		})
	}
}
