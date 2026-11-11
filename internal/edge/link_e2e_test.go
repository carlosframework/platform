package edge

// Linked deployments slice 1, Task 3 (spec §6.2-§6.4, §6.8): the hub serves
// a link-placed forward row ("link/<id>") down the link's own channel
// ("link:<id>/home"), naming the published app in Carlos-Link-App, which it
// strips from every client request. A row whose account does not own the
// link is refused at Reload. No connected home answers the offline page. A
// link channel's credential never passes as a fleet's, and a changed hash
// closes the connection that authenticated with the old one.
//
// The scene is a real hub Edge on its own registry; the home is the real
// tunnelclient loop (startFakeRemoteHost) or a hand registration where the
// test drives the interleaving. Accounts: fwdOwner ("bah") owns the link and
// fleet home; fwdOther ("baj") is the second account.

import (
	"bufio"
	"database/sql"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

const (
	linkTestID    = "0123456789ab"
	linkTestTok   = "link-token-a"
	linkTestTokB  = "link-token-b"
	linkTestHost  = "shop.bah.apps.example.com"
	linkFleetHost = "blog.bah.apps.example.com"
)

var linkTestName = registry.LinkChannelName(linkTestID)

// linkForwardRow is a well-formed link-placed forward row for host on link
// linkID, for account, publishing app "shop".
func linkForwardRow(host, linkID, account string) registry.Route {
	return registry.Route{Host: host, Kind: registry.KindForward, Slug: "shop", App: "shop",
		Account: account, Region: registry.LinkPlacementPrefix + linkID, Channel: "production"}
}

type linkScene struct {
	url     string
	hub     *Edge
	reg     *registry.Registry
	regPath string
}

// newLinkScene is the hub: a registry holding link linkTestID (owned by
// fwdOwner, token linkTestTok, generation 1) and fleet home (owned by
// fwdOwner, box home/box-1 active and never connected), an Edge armed as the
// hub (CARLOS_TUNNEL_HOST set, CARLOS_FLEET empty), and rows, forward rows
// written with PutForward. seed, when non-nil, runs on the registry before
// the tunnels are enabled.
func newLinkScene(t *testing.T, seed func(*registry.Registry), rows ...registry.Route) linkScene {
	t.Helper()
	regPath := filepath.Join(t.TempDir(), "registry.db")
	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertFleet(registry.Fleet{Name: "home", Account: fwdOwner, Bucket: "home-data"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: "home", Label: "box-1", TokenHash: sha256Hex(fwdBox1Tok), Status: "active"}); err != nil {
		t.Fatal(err)
	}
	putLinkChannel(t, reg, fwdOwner, linkTestTok, 1)
	if seed != nil {
		seed(reg)
	}
	hub, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.probers.Stop)
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CARLOS_TUNNEL_HOST", u.Hostname())
	t.Setenv("CARLOS_FLEET", "")
	hub.EnableTunnels(NewTunnelHub(u.Hostname(), nil))
	for _, rt := range rows {
		put := reg.Upsert
		if rt.IsForward() {
			put = reg.PutForward
		}
		if err := put(rt); err != nil {
			t.Fatalf("row %s: %v", rt.Host, err)
		}
	}
	if err := hub.Reload(); err != nil {
		t.Fatal(err)
	}
	return linkScene{url: srv.URL, hub: hub, reg: reg, regPath: regPath}
}

// putLinkChannel writes link linkTestID's channel as the serving console's
// sync would, and fails unless it applied.
func putLinkChannel(t *testing.T, reg *registry.Registry, account, token string, gen uint64) {
	t.Helper()
	applied, err := reg.PutLinkChannel(registry.LinkChannel{LinkID: linkTestID, Account: account,
		TokenHash: sha256Hex(token), Status: "active", Generation: gen})
	if err != nil || !applied {
		t.Fatalf("PutLinkChannel(gen %d) = %v, %v; want applied", gen, applied, err)
	}
}

// linkHome is the home side's handler: it records every Carlos-Link-App it
// is handed (all values, comma-joined, so a duplicated header shows) and
// answers body.
type linkHome struct {
	mu   sync.Mutex
	seen []string
	body string
}

func (h *linkHome) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.seen = append(h.seen, strings.Join(r.Header.Values(tunnelclient.LinkAppHeader), ","))
	h.mu.Unlock()
	io.WriteString(w, h.body)
}

func (h *linkHome) requests() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.seen)
}

// linkDo sends one GET for host to the hub with the extra headers hdr.
func linkDo(t *testing.T, hubURL, host, path string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest("GET", hubURL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s%s: %v", host, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(b)
}

// handDial is one registration made by hand: its status, and on a 101 the
// connection and a channel closed when the home's server on it returns.
type handDial struct {
	status int
	conn   net.Conn
	done   <-chan struct{}
}

// dialByHand registers name with token at the hub's reserved host and, on a
// 101, serves h on the connection as the tunnel client does (upgrade shim
// included). It does not wait for the hub to publish the connection.
func dialByHand(t *testing.T, s linkScene, name, token string, h http.Handler) handDial {
	t.Helper()
	u, err := url.Parse(s.url)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	req := tunnelReq(name, token)
	req.Host = s.hub.tunnels.Host()
	req.Header.Set(tunnelclient.CapsHeader, tunnelclient.CapUpgrade)
	if err := req.Write(conn); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		t.Fatalf("registration %s: %v", name, err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		conn.Close()
		return handDial{status: resp.StatusCode}
	}
	done := make(chan struct{})
	go func() {
		tunnelclient.ServeWith(&readerConn{Conn: conn, r: io.MultiReader(br, conn)}, tunnelclient.Mark(h), tunnelclient.DefaultLimits)
		close(done)
	}()
	return handDial{status: resp.StatusCode, conn: conn, done: done}
}

// waitChannelNot waits up to 5 s for name's live connection to be a
// connection other than old (and not none).
func waitChannelNot(t *testing.T, hub *TunnelHub, name string, old *tunnelConn) *tunnelConn {
	t.Helper()
	deadline := time.Now().Add(e2eReconnectBound)
	for time.Now().Before(deadline) {
		if c := hub.channel(name); c != nil && c != old {
			return c
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s never got a connection other than %p", name, old)
	return nil
}

func waitClosed(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s: still open after 2 s", what)
	}
}

func TestLinkEndToEnd(t *testing.T) {
	s := newLinkScene(t, nil, linkForwardRow(linkTestHost, linkTestID, fwdOwner))
	home := &linkHome{body: "home"}
	t.Cleanup(startFakeRemoteHost(t, s.url, linkTestName, linkTestTok, home))
	waitForTunnelState(t, s.hub.tunnels, linkTestName, "connected", e2eReconnectBound)

	resp, body := linkDo(t, s.url, linkTestHost, "/up", nil)
	if resp.StatusCode != http.StatusOK || body != "home" {
		t.Fatalf("GET /up = %d %q, want the home handler's 200", resp.StatusCode, body)
	}
	if got := home.requests(); !slices.Equal(got, []string{"shop"}) {
		t.Fatalf("the home saw Carlos-Link-App %q, want exactly [shop]", got)
	}
	want := tenancy{Arm: ArmLink, Account: fwdOwner, App: "shop", Link: linkTestID}
	if got := s.hub.current()[linkTestHost].tenancy; got != want {
		t.Fatalf("tenancy = %+v, want %+v", got, want)
	}
}

func TestLinkHeaderFromClientIsStripped(t *testing.T) {
	s := newLinkScene(t, nil, linkForwardRow(linkTestHost, linkTestID, fwdOwner))
	home := &linkHome{body: "home"}
	t.Cleanup(startFakeRemoteHost(t, s.url, linkTestName, linkTestTok, home))
	waitForTunnelState(t, s.hub.tunnels, linkTestName, "connected", e2eReconnectBound)

	resp, body := linkDo(t, s.url, linkTestHost, "/up", map[string]string{tunnelclient.LinkAppHeader: "other"})
	if resp.StatusCode != http.StatusOK || body != "home" {
		t.Fatalf("GET = %d %q, want the home's 200", resp.StatusCode, body)
	}
	if got := home.requests(); !slices.Equal(got, []string{"shop"}) {
		t.Fatalf("the home saw Carlos-Link-App %q, want exactly [shop]: the client's value must not reach it", got)
	}
}

func TestLinkOwnerMismatchRefused(t *testing.T) {
	s := newLinkScene(t, nil, linkForwardRow(linkTestHost, linkTestID, fwdOwner))
	// The link moves to another account behind every registry writer (a
	// channel write would have pruned the row): the row's account, fwdOwner,
	// no longer owns it.
	db, err := sql.Open("sqlite", s.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE link_channels SET account = ? WHERE link_id = ?`, fwdOther, linkTestID); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()
	if err := s.hub.Reload(); err != nil {
		t.Fatal(err)
	}
	links, err := s.reg.LinkOwners()
	if err != nil || links[linkTestID] != fwdOther {
		t.Fatalf("LinkOwners = %v, %v; want the link owned by %s", links, err, fwdOther)
	}
	fleets, err := s.reg.FleetOwners()
	if err != nil {
		t.Fatal(err)
	}
	routes, err := s.reg.List()
	if err != nil {
		t.Fatal(err)
	}
	if why, refused := FleetArmVerdict(routes, ForwardOwners{Fleets: fleets, Links: links}, true, true).Refused[linkTestHost]; !refused {
		t.Fatalf("the verdict does not refuse %s", linkTestHost)
	} else if !strings.Contains(why, fwdOwner) {
		t.Errorf("refusal %q does not name the row's account", why)
	}
	if _, ok := s.hub.current()[linkTestHost]; ok {
		t.Fatalf("%s is in the routing map", linkTestHost)
	}

	home := &linkHome{body: "home"}
	t.Cleanup(startFakeRemoteHost(t, s.url, linkTestName, linkTestTok, home))
	waitForTunnelState(t, s.hub.tunnels, linkTestName, "connected", e2eReconnectBound)
	if resp, body := linkDo(t, s.url, linkTestHost, "/", nil); resp.StatusCode == http.StatusOK || body == "home" {
		t.Fatalf("GET = %d %q, want a refusal", resp.StatusCode, body)
	}
	if got := home.requests(); len(got) != 0 {
		t.Fatalf("the home was dialled %d times for a refused row", len(got))
	}
}

func TestLinkDarkServesOfflinePage(t *testing.T) {
	s := newLinkScene(t, nil,
		linkForwardRow(linkTestHost, linkTestID, fwdOwner),
		forwardRow(linkFleetHost, "home", fwdOwner))
	sink := &memErrSink{}
	s.hub.EnableErrors(sink)

	resp, body := linkDo(t, s.url, linkTestHost, "/", nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("dark link: %d %q, want 503", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Retry-After"); got != "30" {
		t.Errorf("Retry-After = %q, want 30", got)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/html; charset=utf-8", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	for _, want := range []string{
		"<title>" + html.EscapeString("Offline right now") + "</title>",
		html.EscapeString("This app is offline right now"),
		html.EscapeString("It runs at its owner's home, and home is offline at the moment. Try again in a few minutes."),
		`<meta name="robots" content="noindex">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the offline page lacks %q:\n%s", want, body)
		}
	}
	wantCause(t, sink, http.StatusServiceUnavailable, apperr.CauseFleetDark)

	// A fleet row with no connected box keeps today's answer.
	resp, body = linkDo(t, s.url, linkFleetHost, "/", nil)
	if resp.StatusCode != http.StatusServiceUnavailable || body != "fleet unreachable: no connected box\n" {
		t.Fatalf("dark fleet: %d %q, want today's plain 503", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/plain") {
		t.Errorf("dark fleet Content-Type = %q, want text/plain", got)
	}
	if got := resp.Header.Get("Retry-After"); got != "2" {
		t.Errorf("dark fleet Retry-After = %q, want 2", got)
	}
}

func TestLinkRotationClosesChannel(t *testing.T) {
	t.Run("closed on reload, old token refused", func(t *testing.T) {
		s := newLinkScene(t, nil, linkForwardRow(linkTestHost, linkTestID, fwdOwner))
		a := dialByHand(t, s, linkTestName, linkTestTok, namedHandler("home-a"))
		if a.status != http.StatusSwitchingProtocols {
			t.Fatalf("registration with the current token = %d, want 101", a.status)
		}
		waitForTunnelState(t, s.hub.tunnels, linkTestName, "connected", e2eReconnectBound)

		putLinkChannel(t, s.reg, fwdOwner, linkTestTokB, 2)
		if err := s.hub.Reload(); err != nil {
			t.Fatal(err)
		}
		waitClosed(t, a.done, "the connection on the rotated-away token")
		if c := s.hub.tunnels.channel(linkTestName); c != nil {
			t.Fatalf("%s still has a live connection after its hash changed", linkTestName)
		}
		if again := dialByHand(t, s, linkTestName, linkTestTok, namedHandler("home-a")); again.status != http.StatusUnauthorized {
			t.Fatalf("redial with the old token = %d, want 401", again.status)
		}
	})
	t.Run("a redial on the new token during the close keeps its connection", func(t *testing.T) {
		s := newLinkScene(t, nil, linkForwardRow(linkTestHost, linkTestID, fwdOwner))
		a := dialByHand(t, s, linkTestName, linkTestTok, namedHandler("home-a"))
		if a.status != http.StatusSwitchingProtocols {
			t.Fatalf("registration = %d, want 101", a.status)
		}
		waitForTunnelState(t, s.hub.tunnels, linkTestName, "connected", e2eReconnectBound)
		old := s.hub.tunnels.channel(linkTestName)

		var b handDial
		redialled := false
		s.hub.tunnels.beforeLinkClose = func(name string) {
			if name != linkTestName || redialled {
				return
			}
			redialled = true
			b = dialByHand(t, s, linkTestName, linkTestTokB, namedHandler("home-b"))
			if b.status != http.StatusSwitchingProtocols {
				t.Fatalf("redial with the new token = %d, want 101", b.status)
			}
			waitChannelNot(t, s.hub.tunnels, linkTestName, old)
		}
		putLinkChannel(t, s.reg, fwdOwner, linkTestTokB, 2)
		if err := s.hub.Reload(); err != nil {
			t.Fatal(err)
		}
		if !redialled {
			t.Fatal("the reload closed nothing for the link's changed hash")
		}
		waitClosed(t, a.done, "the old connection")
		if c := s.hub.tunnels.channel(linkTestName); c == nil || c == old {
			t.Fatalf("after the close, %s's connection is %p, want the redial's (old %p)", linkTestName, c, old)
		}
		select {
		case <-b.done:
			t.Fatal("the redial on the new token was closed by the rotation")
		default:
		}
		if resp, body := linkDo(t, s.url, linkTestHost, "/", nil); resp.StatusCode != http.StatusOK || body != "home-b" {
			t.Fatalf("GET = %d %q, want 200 from the redial", resp.StatusCode, body)
		}
	})
}

func TestLinkRotateBetweenAuthAndPublish(t *testing.T) {
	s := newLinkScene(t, nil, linkForwardRow(linkTestHost, linkTestID, fwdOwner))
	paused, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	s.hub.tunnels.afterAuth = func(n string) {
		if n == linkTestName {
			once.Do(func() {
				close(paused)
				<-resume
			})
		}
	}
	resumed := false
	t.Cleanup(func() {
		if !resumed {
			close(resume)
		}
	})
	a := dialByHand(t, s, linkTestName, linkTestTok, namedHandler("home-a"))
	if a.status != http.StatusSwitchingProtocols {
		t.Fatalf("registration = %d, want 101", a.status)
	}
	select {
	case <-paused:
	case <-time.After(5 * time.Second):
		t.Fatal("the registration did not reach the publish point within 5 s")
	}
	putLinkChannel(t, s.reg, fwdOwner, linkTestTokB, 2)
	if err := s.hub.Reload(); err != nil {
		t.Fatal(err)
	}
	resumed = true
	close(resume)

	waitClosed(t, a.done, "the connection authenticated on the old token")
	if c := s.hub.tunnels.channel(linkTestName); c != nil {
		t.Fatalf("%s was published after its hash changed", linkTestName)
	}
	if resp, body := linkDo(t, s.url, linkTestHost, "/", nil); resp.StatusCode != http.StatusServiceUnavailable || body == "home-a" {
		t.Fatalf("GET = %d %q, want the offline 503: the connection must never be selected", resp.StatusCode, body)
	}
}

func TestLinkCredentialRefusedByStoreDoor(t *testing.T) {
	// The door over a hub whose auth table holds the link's channel, with a
	// tenancy lookup that answers for every name: only the door's own
	// refusal of a link channel stands between the credential and the store.
	d, store := newTestDoor(t)
	d.hub.SetDynamicAuth(map[string]string{testChannel: sha256Hex(testToken), linkTestName: sha256Hex(linkTestTok)})
	d.fleetAccount = func(string) (string, bool) { return testSqid, true }
	seedObject(t, store, "control/serial", "42")

	if w := doorDo(d, "GET", "/store/o/control/serial", "", nil); w.Code != http.StatusOK {
		t.Fatalf("control: the fleet box's GET = %d, want 200", w.Code)
	}
	for _, target := range []string{"/store/o/control/serial", "/store/o/" + ownKey, storeListPath + "?prefix=control/"} {
		r := doorReq("GET", target, linkTestName, linkTestTok, "")
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		if w.Code != http.StatusNotFound {
			t.Errorf("GET %s with the link's credential = %d, want 404", target, w.Code)
		}
	}
}

func TestConnectedOfFleetIgnoresLinks(t *testing.T) {
	s := newLinkScene(t, nil, linkForwardRow(linkTestHost, linkTestID, fwdOwner))
	t.Cleanup(startFakeRemoteHost(t, s.url, linkTestName, linkTestTok, namedHandler("home")))
	t.Cleanup(startFakeRemoteHost(t, s.url, "home/box-1", fwdBox1Tok, namedHandler("box-1")))
	waitForTunnelState(t, s.hub.tunnels, linkTestName, "connected", e2eReconnectBound)
	waitForTunnelState(t, s.hub.tunnels, "home/box-1", "connected", e2eReconnectBound)

	for _, f := range []string{"home", "link", "link:", "link:" + linkTestID, linkTestID, linkTestName, "", "link:" + linkTestID + "/home"} {
		if slices.Contains(s.hub.tunnels.ConnectedOfFleet(f), linkTestName) {
			t.Errorf("ConnectedOfFleet(%q) names the link channel", f)
		}
	}
	if got := s.hub.tunnels.ConnectedOfFleet("home"); !slices.Equal(got, []string{"home/box-1"}) {
		t.Errorf("ConnectedOfFleet(home) = %v, want [home/box-1]", got)
	}
}

func TestLinkSeenRecorded(t *testing.T) {
	type write struct {
		seq       uint64
		connected bool
	}
	s := newLinkScene(t, func(reg *registry.Registry) {
		// A connection record left by a previous hub process.
		if err := reg.SetLinkSeen(linkTestID, 99, true, time.Now()); err != nil {
			t.Fatal(err)
		}
	}, linkForwardRow(linkTestHost, linkTestID, fwdOwner))
	seen := func() registry.LinkSeen {
		t.Helper()
		m, err := s.reg.LinkSeen()
		if err != nil {
			t.Fatal(err)
		}
		return m[linkTestID]
	}
	if seen().Connected {
		t.Fatal("enabling tunnels did not reset the previous process's connection record")
	}
	writes := make(chan write, 16)
	s.hub.tunnels.linkSeenWritten = func(id string, seq uint64, connected bool) {
		if id == linkTestID {
			writes <- write{seq, connected}
		}
	}
	next := func(what string) write {
		t.Helper()
		select {
		case w := <-writes:
			return w
		case <-time.After(5 * time.Second):
			t.Fatalf("no connection record written for %s within 5 s", what)
		}
		return write{}
	}

	a := dialByHand(t, s, linkTestName, linkTestTok, namedHandler("a"))
	if a.status != http.StatusSwitchingProtocols {
		t.Fatalf("registration = %d", a.status)
	}
	wa := next("the first connect")
	if !wa.connected || !seen().Connected {
		t.Fatalf("after connect: write %+v, record %+v; want connected", wa, seen())
	}

	// A re-register replaces the first connection, which closes; the record
	// stays connected whichever write lands last.
	b := dialByHand(t, s, linkTestName, linkTestTok, namedHandler("b"))
	if b.status != http.StatusSwitchingProtocols {
		t.Fatalf("re-registration = %d", b.status)
	}
	var gotConnect, gotClose bool
	for !(gotConnect && gotClose) {
		w := next("the re-register and the first connection's close")
		switch {
		case w.connected && w.seq != wa.seq:
			gotConnect = true
		case !w.connected && w.seq == wa.seq:
			gotClose = true
		default:
			t.Fatalf("unexpected record write %+v (first connection seq %d)", w, wa.seq)
		}
	}
	waitClosed(t, a.done, "the replaced connection")
	if !seen().Connected {
		t.Fatal("the replaced connection's close marked the link disconnected under its successor")
	}

	b.conn.Close()
	if w := next("the second connection's close"); w.connected {
		t.Fatalf("write %+v, want a disconnect", w)
	}
	if got := seen(); got.Connected || got.At.IsZero() {
		t.Fatalf("after the last close: %+v, want disconnected with a time", got)
	}
}

func TestLinkWebSocket(t *testing.T) {
	s := newLinkScene(t, nil, linkForwardRow(linkTestHost, linkTestID, fwdOwner))
	app := &polBackend{closed: make(chan struct{}, 8)}
	t.Cleanup(startFakeRemoteHost(t, s.url, linkTestName, linkTestTok, app))
	waitForTunnelState(t, s.hub.tunnels, linkTestName, "connected", e2eReconnectBound)

	c, br, resp, body, err := rawUpgrade(s.url, linkTestHost)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("handshake: %d %q, want the home app's 101", resp.StatusCode, body)
	}
	echoes(t, c, br, "hello")

	if _, err := s.reg.RevokeLinkChannel(linkTestID); err != nil {
		t.Fatal(err)
	}
	if err := s.hub.Reload(); err != nil {
		t.Fatal(err)
	}
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if line, err := br.ReadString('\n'); err == nil {
		t.Fatalf("read %q after the revocation, want the socket closed", line)
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("the socket is still open 5 s after the revocation")
	}
	select {
	case <-app.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the home app's socket did not end after the revocation")
	}
}
