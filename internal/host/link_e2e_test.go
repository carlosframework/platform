package host

// Linked deployments slice 1, Task 8 (spec §3 anti-goal 1, §6.2 home
// shapes, §6.3): the home agent's link loop and link handler, end to end.
//
// The scene is two real edges. The hub is a real Edge armed as a tunnel hub
// (edge.NewTunnelHub, EnableTunnels) on its own registry, holding link
// linkE2EID's channel and a link-placed forward row per public app name,
// as the serving console's sync writes them. The home is a real Edge on a
// second registry (0640, as PutHomeLink demands) whose routes are instances
// on Unix sockets; the link loop under test (runLinkLoop) reads the home
// link and its published set from that registry and dials the hub with the
// real tunnelclient.Loop. Visitors talk to the hub over HTTP; "tailnet"
// requests go straight to the home edge's own listener.
//
// The home edge's registry watch is never started: a test drives each
// reload itself, which is how "with the home edge's reload paused" is
// arranged.

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/lbhealth"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/seeds"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

const (
	linkE2EID       = "0123456789ab"
	linkE2ETok      = "link-token-a"
	linkE2ETokB     = "link-token-b"
	linkServingAcct = "bah" // the Carloku account that owns the link
	linkHomeAcct    = "bab" // the home account the apps live in
	linkE2ELabel    = "home-box"
	// linkWatch is the registry watch's interval (edge.Watch's 2 s poll,
	// and the link loop's own watch, linkWatchInterval): the bound within
	// which an unpublished app's open streams must end once reloads
	// resume.
	linkWatch = 2 * time.Second
	// The approved deck's words for the two home refusals, verbatim.
	deckLD50 = "This app is not published from here."
	deckLD51 = "This app isn't running on this box right now."
)

var linkE2EChannel = registry.LinkChannelName(linkE2EID)

func linkSHA(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func linkHomeHost(app string) string    { return app + ".home.example.com" }
func linkPublicHost(name string) string { return name + "." + linkServingAcct + ".apps.example.com" }

// linkSeen is what a home app saw of one request.
type linkSeen struct {
	Method, Path, Host, XFH, XFP, XFF, LinkApp, ImportVerify, Purge, Cookie string
	// SimReq is the simulation's request tag (linkSimReqHeader), "" for
	// every other test.
	SimReq string
}

// linkTestApp is a home app on a Unix socket. It records every request and
// answers by path:
//
//	/sse   an event stream that stays open until the request ends
//	/ws    a raw upgrade (refused unless Origin is https://<Host>) that echoes
//	/form  a POST refused unless Origin is https://<Host>
//	/c     a cacheable answer carrying a counter
//	/purge an answer purging /c under Carlos-Purge-Host: <its Host>
//	else   its own name, with X-App
type linkTestApp struct {
	name, host, sock string
	mu               sync.Mutex
	seen             []linkSeen
	hits             atomic.Int32
	streamEnded      chan string
	conns            []net.Conn
}

func startLinkApp(t *testing.T, name string) *linkTestApp {
	t.Helper()
	a := &linkTestApp{name: name, host: linkHomeHost(name), sock: filepath.Join(t.TempDir(), name+".sock"), streamEnded: make(chan string, 16)}
	ln, err := net.Listen("unix", a.sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: a}
	go srv.Serve(ln)
	t.Cleanup(func() {
		srv.Close()
		a.mu.Lock()
		for _, c := range a.conns {
			c.Close()
		}
		a.mu.Unlock()
	})
	return a
}

func (a *linkTestApp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.seen = append(a.seen, linkSeen{Method: r.Method, Path: r.URL.Path, Host: r.Host,
		XFH: r.Header.Get("X-Forwarded-Host"), XFP: r.Header.Get("X-Forwarded-Proto"), XFF: strings.Join(r.Header.Values("X-Forwarded-For"), ", "),
		LinkApp: strings.Join(r.Header.Values(tunnelclient.LinkAppHeader), ","), ImportVerify: r.Header.Get(edge.ImportVerifyHeader),
		Purge: r.Header.Get(edge.PurgeHeader), Cookie: r.Header.Get("Cookie"), SimReq: r.Header.Get(linkSimReqHeader)})
	a.mu.Unlock()
	originOK := func() bool { o := r.Header.Get("Origin"); return o != "" && o == "https://"+r.Host }
	switch r.URL.Path {
	case "/sse":
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "data: hello\n\n")
		http.NewResponseController(w).Flush()
		<-r.Context().Done()
		a.streamEnded <- "sse"
	case "/ws":
		if !originOK() {
			http.Error(w, "origin", http.StatusForbidden)
			return
		}
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		a.mu.Lock()
		a.conns = append(a.conns, conn)
		a.mu.Unlock()
		brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		brw.Flush()
		go func() {
			defer conn.Close()
			buf := make([]byte, 64)
			for {
				n, err := brw.Read(buf)
				if err != nil {
					a.streamEnded <- "ws"
					return
				}
				if _, err := conn.Write(buf[:n]); err != nil {
					a.streamEnded <- "ws"
					return
				}
			}
		}()
	case "/form":
		if r.Method != http.MethodPost || !originOK() {
			http.Error(w, "origin", http.StatusForbidden)
			return
		}
		io.WriteString(w, "form ok")
	case "/c":
		w.Header().Set("Cache-Control", "public, max-age=60")
		fmt.Fprintf(w, "%s-%d", a.name, a.hits.Add(1))
	case "/purge":
		// The app names the host it was asked on, as shared code does.
		w.Header().Set(edge.PurgeHeader, "/c")
		w.Header().Set(edge.PurgeHostHeader, r.Host)
		io.WriteString(w, "purged")
	default:
		w.Header().Set("X-App", a.name)
		io.WriteString(w, a.name)
	}
}

func (a *linkTestApp) requests() []linkSeen {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]linkSeen(nil), a.seen...)
}

// linkCountingReg counts ClaimHomeLink calls on top of the real registry.
type linkCountingReg struct {
	*registry.Registry
	claims atomic.Int32
}

func (c *linkCountingReg) ClaimHomeLink(label string) (bool, error) {
	c.claims.Add(1)
	return c.Registry.ClaimHomeLink(label)
}

type linkWorld struct {
	hub      *edge.Edge
	hubReg   *registry.Registry
	tunnels  *edge.TunnelHub
	hubURL   string
	home     *edge.Edge
	homeReg  *registry.Registry
	homePath string
	tailnet  string
	apps     map[string]*linkTestApp
	passes   atomic.Int64
	loopReg  linkRegistry
	getenv   func(string) string
	stopLoop func()
	// watch, when non-zero, is the loop's own registry watch
	// (linkLoopDeps.watch); else linkWatchInterval.
	watch time.Duration
}

// newLinkWorld builds the hub and the home. Home apps shop, admin and blog
// run on sockets with routes in linkHomeAcct. With linked, the home holds
// link linkE2EID (token linkE2ETok, tunnel URL the hub) and publishes each
// of published (public name -> home app); the hub holds a link forward row
// for each public name. The link loop is not started.
func newLinkWorld(t *testing.T, linked bool, published map[string]string) *linkWorld {
	t.Helper()
	w := &linkWorld{apps: map[string]*linkTestApp{}}
	w.getenv = func(string) string { return "" }

	// The hub.
	var err error
	w.hubReg, err = registry.Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	if applied, err := w.hubReg.PutLinkChannel(registry.LinkChannel{LinkID: linkE2EID, Account: linkServingAcct,
		TokenHash: linkSHA(linkE2ETok), Status: "active", Generation: 1}); err != nil || !applied {
		t.Fatalf("PutLinkChannel = %v, %v", applied, err)
	}
	w.hub, err = edge.New(w.hubReg, nil)
	if err != nil {
		t.Fatal(err)
	}
	hubSrv := httptest.NewServer(w.hub)
	t.Cleanup(hubSrv.Close)
	w.hubURL = hubSrv.URL
	u, _ := url.Parse(hubSrv.URL)
	t.Setenv("CARLOS_TUNNEL_HOST", u.Hostname())
	t.Setenv("CARLOS_FLEET", "")
	w.tunnels = edge.NewTunnelHub(u.Hostname(), nil)
	w.hub.EnableTunnels(w.tunnels)
	for name := range published {
		w.hubRow(t, linkPublicHost(name), name)
	}
	if err := w.hub.Reload(); err != nil {
		t.Fatal(err)
	}

	// The home.
	w.homePath = filepath.Join(t.TempDir(), "registry.db")
	w.homeReg, err = registry.Open(w.homePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Chmod(w.homePath+suffix, 0o640); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"shop", "admin", "blog"} {
		a := startLinkApp(t, name)
		w.apps[name] = a
		w.homeRoute(t, a.host, name, a.sock)
	}
	if linked {
		w.putLink(t, linkE2ETok)
		for name, app := range published {
			w.publish(t, name, app)
		}
	}
	w.home, err = edge.New(w.homeReg, nil)
	if err != nil {
		t.Fatal(err)
	}
	homeSrv := httptest.NewServer(w.home)
	t.Cleanup(homeSrv.Close)
	w.tailnet = homeSrv.URL
	w.loopReg = w.homeReg
	return w
}

func (w *linkWorld) homeRoute(t *testing.T, host, app, sock string) {
	t.Helper()
	if err := w.homeReg.Upsert(registry.Route{Host: host, Slug: app, Kind: "instance", Socket: sock, Status: "ready",
		App: app, Account: linkHomeAcct, Channel: "production"}); err != nil {
		t.Fatal(err)
	}
}

func (w *linkWorld) hubRow(t *testing.T, host, app string) {
	t.Helper()
	if err := w.hubReg.PutForward(registry.Route{Host: host, Kind: registry.KindForward, Slug: app, App: app,
		Account: linkServingAcct, Region: registry.LinkPlacementPrefix + linkE2EID, Channel: "production"}); err != nil {
		t.Fatalf("hub row %s: %v", host, err)
	}
	if err := w.hub.Reload(); err != nil {
		t.Fatal(err)
	}
}

func (w *linkWorld) putLink(t *testing.T, token string) {
	t.Helper()
	if err := w.homeReg.PutHomeLink(registry.HomeLink{ID: linkE2EID, ServingURL: "https://console.example.com",
		TunnelURL: w.hubURL, Token: token, Account: linkServingAcct, AppsDomain: "apps.example.com"}); err != nil {
		t.Fatal(err)
	}
}

func (w *linkWorld) publish(t *testing.T, name, app string) {
	t.Helper()
	if err := w.homeReg.PutHomeLinkApp(registry.HomeLinkApp{Name: name, HomeAccount: linkHomeAcct, HomeApp: app, HomeHost: linkHomeHost(app)}); err != nil {
		t.Fatal(err)
	}
}

func (w *linkWorld) reloadHome(t *testing.T) {
	t.Helper()
	if err := w.home.Reload(); err != nil {
		t.Fatal(err)
	}
}

// startLoop runs the link loop under test until the test ends.
func (w *linkWorld) startLoop(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runLinkLoop(ctx, linkLoopDeps{edge: w.home, reg: w.loopReg, label: linkE2ELabel, getenv: w.getenv,
			onPass: func() { w.passes.Add(1) }, logf: t.Logf, watch: w.watch})
	}()
	var once sync.Once
	w.stopLoop = func() {
		once.Do(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(15 * time.Second):
				t.Error("the link loop did not stop")
			}
		})
	}
	t.Cleanup(w.stopLoop)
}

func (w *linkWorld) waitConnected(t *testing.T) {
	t.Helper()
	linkWait(t, "the link channel connected", func() bool { return w.tunnels.State(linkE2EChannel) == "connected" })
}

func linkWait(t *testing.T, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout: %s", what)
}

var linkNoRedirect = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// do sends one request to base with Host host and returns the answer.
func linkDoTo(t *testing.T, base, method, host, path string, hdr http.Header, body string) (*http.Response, string) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, base+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	for k, vs := range hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := linkNoRedirect.Do(req)
	if err != nil {
		t.Fatalf("%s %s%s: %v", method, host, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(b)
}

// via sends a visitor's request to the hub for public name.
func (w *linkWorld) via(t *testing.T, method, name, path string, hdr http.Header, body string) (*http.Response, string) {
	t.Helper()
	return linkDoTo(t, w.hubURL, method, linkPublicHost(name), path, hdr, body)
}

// openSSE opens /sse on public name through the hub and returns a channel
// closed when the stream ends.
func (w *linkWorld) openSSE(t *testing.T, name string) <-chan struct{} {
	t.Helper()
	req, err := http.NewRequest("GET", w.hubURL+"/sse", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = linkPublicHost(name)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE: %d", resp.StatusCode)
	}
	br := bufio.NewReader(resp.Body)
	if line, err := br.ReadString('\n'); err != nil || line != "data: hello\n" {
		t.Fatalf("SSE first line %q, %v", line, err)
	}
	ended := make(chan struct{})
	go func() {
		io.Copy(io.Discard, br)
		close(ended)
	}()
	return ended
}

// openWS opens a raw upgrade to /ws on public name through the hub, checks
// one echo, and returns a channel closed when the connection ends.
func (w *linkWorld) openWS(t *testing.T, name string) <-chan struct{} {
	t.Helper()
	conn, br := linkUpgrade(t, w.hubURL, linkPublicHost(name), "https://"+linkPublicHost(name))
	ended := make(chan struct{})
	go func() {
		io.Copy(io.Discard, br)
		close(ended)
	}()
	_ = conn
	return ended
}

// linkUpgrade sends a raw upgrade for host to base, insists on a 101 and
// one echo, and returns the connection and its reader.
func linkUpgrade(t *testing.T, base, host, origin string) (net.Conn, *bufio.Reader) {
	t.Helper()
	u, _ := url.Parse(base)
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "GET /ws HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nOrigin: %s\r\n\r\n", host, origin)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("upgrade to %s: %d %q", host, resp.StatusCode, b)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo %q, %v", buf, err)
	}
	conn.SetReadDeadline(time.Time{})
	return conn, br
}

func linkEndsWithin(t *testing.T, what string, ended <-chan struct{}, from time.Time, bound time.Duration) {
	t.Helper()
	select {
	case <-ended:
		if took := time.Since(from); took > bound {
			t.Errorf("%s ended after %s, want within %s", what, took, bound)
		}
	case <-time.After(bound + 3*time.Second):
		t.Fatalf("%s still open %s after reloads resumed", what, bound+3*time.Second)
	}
}

func wantStatus(t *testing.T, what string, resp *http.Response, body string, status int, bodyHas string) {
	t.Helper()
	if resp.StatusCode != status || !strings.Contains(body, bodyHas) {
		t.Fatalf("%s: %d %q, want %d containing %q", what, resp.StatusCode, body, status, bodyHas)
	}
}

// newLinkedWorld is the common scene: linked, shop published as shop, the
// loop running and connected.
func newLinkedWorld(t *testing.T, published map[string]string) *linkWorld {
	t.Helper()
	if published == nil {
		published = map[string]string{"shop": "shop"}
	}
	w := newLinkWorld(t, true, published)
	w.startLoop(t)
	w.waitConnected(t)
	return w
}

func TestLinkServesPublishedApp(t *testing.T) {
	w := newLinkedWorld(t, nil)
	resp, body := w.via(t, "GET", "shop", "/hello", nil, "")
	wantStatus(t, "GET shop", resp, body, http.StatusOK, "shop")
	if resp.Header.Get("X-App") != "shop" {
		t.Fatalf("X-App = %q", resp.Header.Get("X-App"))
	}
	seen := w.apps["shop"].requests()
	if len(seen) != 1 || seen[0].Path != "/hello" {
		t.Fatalf("shop saw %+v", seen)
	}
	if seen[0].LinkApp != "" {
		t.Errorf("the app saw Carlos-Link-App %q", seen[0].LinkApp)
	}
	l, err := w.homeReg.HomeLink()
	if err != nil || l.BoxLabel != linkE2ELabel {
		t.Fatalf("HomeLink = %+v, %v; want claimed by %s", l, err, linkE2ELabel)
	}
	linkWait(t, "state connected", func() bool {
		l, err := w.homeReg.HomeLink()
		return err == nil && l.State == registry.HomeLinkConnected
	})
}

func TestLinkRefusesUnpublished(t *testing.T) {
	w := newLinkedWorld(t, nil)
	// A hub that names a publication home never made.
	w.hubRow(t, linkPublicHost("admin"), "admin")
	// A hub row that would send down the link channel with no publication
	// header at all: a -tunnel route naming the link's channel.
	if err := w.hubReg.Upsert(registry.Route{Host: "raw.example.com", Slug: "raw", Kind: "instance", Tunnel: linkE2EChannel,
		Status: "ready", App: "raw", Account: linkServingAcct, Channel: "production"}); err != nil {
		t.Fatal(err)
	}
	// A hub that names shop while sending admin's home Host.
	w.hubRow(t, linkHomeHost("admin"), "shop")
	if err := w.hub.Reload(); err != nil {
		t.Fatal(err)
	}

	resp, body := w.via(t, "GET", "admin", "/", nil, "")
	wantStatus(t, "Carlos-Link-App: admin", resp, body, http.StatusNotFound, deckLD50)
	// The hub's dispatch refuses a row whose Tunnel is no fleet tunnel name
	// (DispatchArm: ValidTunnelName), so this row reaches no channel at all,
	// whatever header the client sends.
	resp, body = linkDoTo(t, w.hubURL, "GET", "raw.example.com", "/", http.Header{tunnelclient.LinkAppHeader: {"shop"}}, "")
	if resp.StatusCode != http.StatusNotFound || strings.Contains(body, deckLD50) {
		t.Fatalf("a -tunnel row naming the link's channel: %d %q, want the hub's own 404", resp.StatusCode, body)
	}
	// Home's refusal stays the backstop: a request down the channel with no
	// publication header is LD-C50, before anything is served.
	h := linkHandler{reg: w.homeReg, linkID: linkE2EID, serve: func(http.ResponseWriter, *http.Request, edge.LinkedTarget) {
		t.Error("a request with no publication header was served")
	}}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), deckLD50) {
		t.Fatalf("no header at home: %d %q, want 404 %q", rec.Code, rec.Body.String(), deckLD50)
	}
	resp, body = linkDoTo(t, w.hubURL, "GET", linkHomeHost("admin"), "/", nil, "")
	wantStatus(t, "shop named with admin's Host", resp, body, http.StatusOK, "shop")

	if got := w.apps["admin"].requests(); len(got) != 0 {
		t.Fatalf("admin saw %d requests through the link: %+v", len(got), got)
	}
	if got := w.apps["shop"].requests(); len(got) != 1 || got[0].Host != linkHomeHost("admin") {
		t.Fatalf("shop saw %+v, want the one request carrying the public Host the hub sent", got)
	}
}

func TestLinkUnpublishStopsServing(t *testing.T) {
	w := newLinkedWorld(t, map[string]string{"shop": "shop", "blog": "blog"})
	sse := w.openSSE(t, "shop")
	ws := w.openWS(t, "shop")

	// Reload paused: the home edge has not reloaded since the unpublish.
	if ok, err := w.homeReg.DeleteHomeLinkApp("shop"); err != nil || !ok {
		t.Fatalf("DeleteHomeLinkApp = %v, %v", ok, err)
	}
	resp, body := w.via(t, "GET", "shop", "/after", nil, "")
	wantStatus(t, "the next request after unpublish", resp, body, http.StatusNotFound, deckLD50)
	for _, s := range w.apps["shop"].requests() {
		if s.Path == "/after" {
			t.Fatal("shop saw a request after it was unpublished")
		}
	}

	// Reloads resume: the next watch tick.
	resumed := time.Now()
	w.reloadHome(t)
	linkEndsWithin(t, "the open SSE response", sse, resumed, linkWatch)
	linkEndsWithin(t, "the open WebSocket", ws, resumed, linkWatch)

	w.waitConnected(t)
	linkWait(t, "blog through the new connection", func() bool {
		resp, body := w.via(t, "GET", "blog", "/", nil, "")
		return resp.StatusCode == http.StatusOK && body == "blog"
	})
}

func TestLinkHostReassigned(t *testing.T) {
	w := newLinkedWorld(t, nil)
	// Host H (shop's home host) now points at app admin's socket.
	if err := w.homeReg.Upsert(registry.Route{Host: linkHomeHost("shop"), Slug: "admin", Kind: "instance", Socket: w.apps["admin"].sock,
		Status: "ready", App: "admin", Account: linkHomeAcct, Channel: "production"}); err != nil {
		t.Fatal(err)
	}
	w.reloadHome(t)
	resp, body := w.via(t, "GET", "shop", "/", nil, "")
	wantStatus(t, "shop after its host moved to admin", resp, body, http.StatusBadGateway, deckLD51)
	if got := w.apps["admin"].requests(); len(got) != 0 {
		t.Fatalf("admin saw %+v", got)
	}
}

func TestLinkIgnoresPathMapAndEdgeHandlers(t *testing.T) {
	w := newLinkedWorld(t, map[string]string{"shop": "shop", "stat": "stat"})
	admin := w.apps["admin"]
	// A prefix on shop's host that selects admin.
	if err := w.homeReg.UpsertPath(registry.RoutePath{Host: linkHomeHost("shop"), Prefix: "adm", Target: linkHomeHost("admin"),
		Account: linkHomeAcct, App: "shop"}); err != nil {
		t.Fatal(err)
	}
	// An edge-owned status handler host, published.
	if err := w.homeReg.Upsert(registry.Route{Host: linkHomeHost("stat"), Slug: "stat", Kind: "status", Status: "ready",
		App: "stat", Account: linkHomeAcct, Channel: "production"}); err != nil {
		t.Fatal(err)
	}
	shopHash, err := gate.Hash("shop-password")
	if err != nil {
		t.Fatal(err)
	}
	adminHash, err := gate.Hash("admin-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.homeReg.SetGate(linkHomeHost("shop"), shopHash, ""); err != nil {
		t.Fatal(err)
	}
	if err := w.homeReg.SetGate(linkHomeHost("admin"), adminHash, ""); err != nil {
		t.Fatal(err)
	}
	w.reloadHome(t)

	// The tailnet sees the prefix map and judges the login by admin's gate:
	// the map is live, so the link's answers below are the pin's doing.
	form := func(pass string) string {
		return url.Values{"password": {pass}, "next": {"/adm/"}}.Encode()
	}
	formHdr := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}
	if resp, body := linkDoTo(t, w.tailnet, "POST", linkHomeHost("shop"), gate.LoginPath, formHdr, form("admin-password")); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("tailnet login with admin's password: %d %q, want 303 (admin's gate)", resp.StatusCode, body)
	}
	before := len(admin.requests())

	resp, body := w.via(t, "GET", "shop", "/adm/x", nil, "")
	wantStatus(t, "a prefix path through the link", resp, body, http.StatusUnauthorized, "")
	resp, body = w.via(t, "POST", "shop", gate.LoginPath, formHdr, form("admin-password"))
	if resp.StatusCode == http.StatusSeeOther {
		t.Fatalf("admin's password passed shop's gate through the link: %d %q", resp.StatusCode, body)
	}
	resp, body = w.via(t, "POST", "shop", gate.LoginPath, formHdr, form("shop-password"))
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("shop's password through the link: %d %q, want 303 (shop's gate)", resp.StatusCode, body)
	}
	cookie := resp.Header.Get("Set-Cookie")
	name, value, _ := strings.Cut(strings.Split(cookie, ";")[0], "=")
	resp, body = w.via(t, "GET", "shop", "/adm/x", http.Header{"Cookie": {name + "=" + value}}, "")
	wantStatus(t, "a prefix path with shop's cookie", resp, body, http.StatusOK, "shop")

	resp, body = w.via(t, "GET", "stat", "/", nil, "")
	wantStatus(t, "a published status host", resp, body, http.StatusBadGateway, deckLD51)

	if got := admin.requests(); len(got) != before {
		t.Fatalf("admin saw %+v through the link", got[before:])
	}
}

func TestLinkReuseNameBetweenTicks(t *testing.T) {
	w := newLinkedWorld(t, map[string]string{"demo": "shop"})
	sse := w.openSSE(t, "demo")
	ws := w.openWS(t, "demo")

	// Between two watch ticks: demo stops naming shop and starts naming admin.
	if ok, err := w.homeReg.DeleteHomeLinkApp("demo"); err != nil || !ok {
		t.Fatalf("DeleteHomeLinkApp = %v, %v", ok, err)
	}
	w.publish(t, "demo", "admin")
	resumed := time.Now()
	w.reloadHome(t)
	linkEndsWithin(t, "shop's SSE response under demo", sse, resumed, linkWatch)
	linkEndsWithin(t, "shop's WebSocket under demo", ws, resumed, linkWatch)

	w.waitConnected(t)
	linkWait(t, "demo now serves admin", func() bool {
		resp, body := w.via(t, "GET", "demo", "/", nil, "")
		return resp.StatusCode == http.StatusOK && body == "admin"
	})
}

func TestLinkGateLoginFromPublicOrigin(t *testing.T) {
	w := newLinkedWorld(t, nil)
	hash, err := gate.Hash("shop-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.homeReg.SetGate(linkHomeHost("shop"), hash, ""); err != nil {
		t.Fatal(err)
	}
	w.reloadHome(t)
	form := url.Values{"password": {"shop-password"}, "next": {"/in"}}.Encode()
	hdr := func(origin string) http.Header {
		return http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "Origin": {origin}}
	}
	resp, body := w.via(t, "POST", "shop", gate.LoginPath, hdr("https://evil.example.com"), form)
	wantStatus(t, "a login from another origin", resp, body, http.StatusForbidden, "")
	resp, body = w.via(t, "POST", "shop", gate.LoginPath, hdr("https://"+linkPublicHost("shop")), form)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/in" {
		t.Fatalf("a login from the public origin: %d %q (Location %q), want 303 to /in", resp.StatusCode, body, resp.Header.Get("Location"))
	}
	cookie := strings.Split(resp.Header.Get("Set-Cookie"), ";")[0]
	resp, body = w.via(t, "GET", "shop", "/in", http.Header{"Cookie": {cookie}}, "")
	wantStatus(t, "with the cookie", resp, body, http.StatusOK, "shop")
	if got := w.apps["shop"].requests(); len(got) != 1 || strings.Contains(got[0].Cookie, gate.CookieName) {
		t.Fatalf("shop saw %+v; want one request, gate cookie stripped", got)
	}
}

func TestLinkNoHomeCacheReplay(t *testing.T) {
	w := newLinkedWorld(t, nil)
	w.home.EnableCache(edge.NewCache(64, 1<<20))
	host := linkHomeHost("shop")

	// Linked first: a tailnet request must not get the linked answer.
	_, b1 := w.via(t, "GET", "shop", "/c", nil, "")
	_, b2 := linkDoTo(t, w.tailnet, "GET", host, "/c", nil, "")
	if b1 != "shop-1" || b2 != "shop-2" {
		t.Fatalf("linked %q then tailnet %q, want shop-1 then shop-2", b1, b2)
	}
	// The tailnet answer is cached for the tailnet ...
	if _, b := linkDoTo(t, w.tailnet, "GET", host, "/c", nil, ""); b != "shop-2" {
		t.Fatalf("second tailnet GET = %q, want the cached shop-2 (the cache is on)", b)
	}
	// ... and never replayed through the link.
	if _, b := w.via(t, "GET", "shop", "/c", nil, ""); b != "shop-3" {
		t.Fatalf("linked GET after a cached tailnet answer = %q, want shop-3 from the app", b)
	}
	if _, b := w.via(t, "GET", "shop", "/c", nil, ""); b != "shop-4" {
		t.Fatalf("a second linked GET = %q, want shop-4: linked requests are never cached", b)
	}
	if _, b := linkDoTo(t, w.tailnet, "GET", host, "/c", nil, ""); b != "shop-2" {
		t.Fatalf("tailnet GET = %q, want the cached shop-2 still", b)
	}
	// A linked answer whose Carlos-Purge-Host names the public host (the
	// Host the app was sent) purges the route's own entries.
	if resp, b := w.via(t, "GET", "shop", "/purge", nil, ""); resp.StatusCode != http.StatusOK || b != "purged" ||
		resp.Header.Get(edge.PurgeHeader) != "" || resp.Header.Get(edge.PurgeHostHeader) != "" {
		t.Fatalf("purge: %d %q %v", resp.StatusCode, b, resp.Header)
	}
	if _, b := linkDoTo(t, w.tailnet, "GET", host, "/c", nil, ""); b != "shop-5" {
		t.Fatalf("tailnet GET after a linked purge = %q, want shop-5 from the app", b)
	}
}

func TestLinkGatedAppRefused(t *testing.T) {
	w := newLinkedWorld(t, nil)
	hash, err := gate.Hash("shop-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.homeReg.SetGate(linkHomeHost("shop"), hash, ""); err != nil {
		t.Fatal(err)
	}
	w.reloadHome(t)
	resp, body := w.via(t, "GET", "shop", "/", nil, "")
	wantStatus(t, "a gated app through the link", resp, body, http.StatusUnauthorized, "")
	if got := w.apps["shop"].requests(); len(got) != 0 {
		t.Fatalf("shop saw %+v", got)
	}
}

func TestLinkImportGatedAppRefused(t *testing.T) {
	w := newLinkedWorld(t, nil)
	const token = "verify-token"
	db, err := sql.Open("sqlite", w.homePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE routes SET import_gate = ? WHERE host = ?`, seeds.HashToken(token), linkHomeHost("shop")); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()
	w.reloadHome(t)
	hdr := http.Header{edge.ImportVerifyHeader: {token}}

	// On the tailnet the verify token passes the gate (and is stripped).
	resp, body := linkDoTo(t, w.tailnet, "GET", linkHomeHost("shop"), "/verify", hdr, "")
	wantStatus(t, "the tailnet verify", resp, body, http.StatusOK, "shop")
	seen := w.apps["shop"].requests()
	if len(seen) != 1 || seen[0].ImportVerify != "" {
		t.Fatalf("shop saw %+v", seen)
	}
	// Through the link the client's token never arrives: 503.
	resp, body = w.via(t, "GET", "shop", "/verify", hdr, "")
	wantStatus(t, "the link with a client's verify token", resp, body, http.StatusServiceUnavailable, "")
	if got := w.apps["shop"].requests(); len(got) != 1 {
		t.Fatalf("shop saw %+v through the link", got[1:])
	}
}

func TestLinkAppSeesPublicOrigin(t *testing.T) {
	w := newLinkedWorld(t, nil)
	public := linkPublicHost("shop")
	resp, body := w.via(t, "GET", "shop", "/hello", nil, "")
	wantStatus(t, "GET", resp, body, http.StatusOK, "shop")
	seen := w.apps["shop"].requests()
	if len(seen) != 1 || seen[0].Host != public || seen[0].XFH != public || seen[0].XFP != "https" {
		t.Fatalf("shop saw %+v; want Host and X-Forwarded-Host %s, X-Forwarded-Proto https", seen, public)
	}
	resp, body = w.via(t, "POST", "shop", "/form", http.Header{"Origin": {"https://" + public},
		"Content-Type": {"application/x-www-form-urlencoded"}}, "a=1")
	wantStatus(t, "a form POST from the public origin", resp, body, http.StatusOK, "form ok")
	linkUpgrade(t, w.hubURL, public, "https://"+public)
}

func TestLinkPinSkipsEdgeHandlers(t *testing.T) {
	w := newLinkedWorld(t, nil)
	shop := w.apps["shop"]
	// Through the hub: paths the edge answers for itself on other listeners.
	for _, p := range []string{"/.well-known/acme-challenge/x", lbhealth.Path} {
		resp, body := w.via(t, "GET", "shop", p, nil, "")
		wantStatus(t, p+" through the link", resp, body, http.StatusOK, "shop")
	}
	// With the pin set directly: what a hub would never send but a
	// misbehaving one could. Each reaches the pinned app.
	want := edge.LinkedTarget{Host: linkHomeHost("shop"), Account: linkHomeAcct, App: "shop", PublicHost: linkPublicHost("shop")}
	cases := []struct {
		method, path string
		hdr          http.Header
	}{
		{"POST", edge.HADrainPath, nil},
		{"POST", edge.HATakePath, nil},
		{"GET", "/__carlos/replica-probe", http.Header{tunnelclient.ReplicaProbeHeader: {"1"}}},
		{"POST", "/.carlos/burst-notice", http.Header{"X-Carlos-Burst-Auth": {"x"}}},
		{"PURGE", "/x", http.Header{edge.PurgeHeader: {"/x"}}},
		{"GET", lbhealth.Path, nil},
		{"GET", "/.well-known/acme-challenge/y", nil},
	}
	for _, c := range cases {
		req := httptest.NewRequest(c.method, "http://"+linkPublicHost("shop")+c.path, strings.NewReader("{}"))
		for k, vs := range c.hdr {
			req.Header[k] = vs
		}
		rec := httptest.NewRecorder()
		w.home.ServeLinked(rec, req, want)
		if rec.Code != http.StatusOK || rec.Body.String() != "shop" {
			t.Errorf("%s %s with a pin: %d %q, want the pinned app", c.method, c.path, rec.Code, rec.Body.String())
		}
	}
	seen := shop.requests()
	if len(seen) != 2+len(cases) {
		t.Fatalf("shop saw %d requests, want %d", len(seen), 2+len(cases))
	}
	for _, s := range seen {
		if s.Purge != "" {
			t.Errorf("shop saw Carlos-Purge %q on %s", s.Purge, s.Path)
		}
	}
	// A pin to a host that is not the published app's local instance.
	for _, bad := range []edge.LinkedTarget{
		{Host: linkHomeHost("shop"), Account: linkHomeAcct, App: "admin", PublicHost: want.PublicHost},
		{Host: linkHomeHost("shop"), Account: "zzz", App: "shop", PublicHost: want.PublicHost},
		{Host: "nowhere.example.com", Account: linkHomeAcct, App: "shop", PublicHost: want.PublicHost},
	} {
		rec := httptest.NewRecorder()
		w.home.ServeLinked(rec, httptest.NewRequest("GET", "http://x/", nil), bad)
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), deckLD51) {
			t.Errorf("pin %+v: %d %q, want 502", bad, rec.Code, rec.Body.String())
		}
	}
	if len(shop.requests()) != len(seen) || len(w.apps["admin"].requests()) != 0 {
		t.Fatal("a refused pin reached an app")
	}
}

func TestLinkLoopFollowsRegistry(t *testing.T) {
	w := newLinkWorld(t, false, map[string]string{"shop": "shop"})
	w.startLoop(t)
	linkWait(t, "a first pass", func() bool { return w.passes.Load() >= 1 })
	if s := w.tunnels.State(linkE2EChannel); s != "" {
		t.Fatalf("unlinked: channel state %q, want none", s)
	}

	// Linked: the loop dials within one reload.
	w.putLink(t, linkE2ETok)
	w.publish(t, "shop", "shop")
	w.reloadHome(t)
	w.waitConnected(t)
	if resp, body := w.via(t, "GET", "shop", "/", nil, ""); resp.StatusCode != http.StatusOK || body != "shop" {
		t.Fatalf("after link: %d %q", resp.StatusCode, body)
	}

	// Rotated: the hub takes only the new token, and the loop redials with it.
	if applied, err := w.hubReg.PutLinkChannel(registry.LinkChannel{LinkID: linkE2EID, Account: linkServingAcct,
		TokenHash: linkSHA(linkE2ETokB), Status: "active", Generation: 2}); err != nil || !applied {
		t.Fatalf("rotate on the hub: %v, %v", applied, err)
	}
	if err := w.hub.Reload(); err != nil {
		t.Fatal(err)
	}
	w.putLink(t, linkE2ETokB)
	w.reloadHome(t)
	linkWait(t, "shop through the rotated link", func() bool {
		resp, body := w.via(t, "GET", "shop", "/", nil, "")
		return resp.StatusCode == http.StatusOK && body == "shop"
	})

	// Unlinked: the loop stops and stays stopped.
	if err := w.homeReg.DeleteHomeLink(); err != nil {
		t.Fatal(err)
	}
	w.reloadHome(t)
	linkWait(t, "the channel dropped", func() bool { return w.tunnels.State(linkE2EChannel) != "connected" })
	time.Sleep(1500 * time.Millisecond)
	if s := w.tunnels.State(linkE2EChannel); s == "connected" {
		t.Fatal("the loop redialled after unlink")
	}
	if resp, _ := w.via(t, "GET", "shop", "/", nil, ""); resp.StatusCode == http.StatusOK {
		t.Fatal("shop still served after unlink")
	}
}

func TestFleetBoxNeverClaims(t *testing.T) {
	w := newLinkWorld(t, true, map[string]string{"shop": "shop"})
	counting := &linkCountingReg{Registry: w.homeReg}
	w.loopReg = counting
	env := map[string]string{"CARLOS_TUNNEL_URL": "https://hub.example.com", "CARLOS_TUNNEL_TOKEN": "t", "CARLOS_TUNNEL_NAME": "home/box-1"}
	w.getenv = func(k string) string { return env[k] }
	w.startLoop(t)
	linkWait(t, "a first pass", func() bool { return w.passes.Load() >= 1 })
	for i := 0; i < 3; i++ {
		n := w.passes.Load()
		w.reloadHome(t)
		linkWait(t, "a pass after the reload", func() bool { return w.passes.Load() > n })
	}
	if n := counting.claims.Load(); n != 0 {
		t.Fatalf("ClaimHomeLink called %d times on a fleet box", n)
	}
	if l, err := w.homeReg.HomeLink(); err != nil || l.BoxLabel != "" {
		t.Fatalf("HomeLink = %+v, %v; want unclaimed", l, err)
	}
	if s := w.tunnels.State(linkE2EChannel); s != "" {
		t.Fatalf("a fleet box dialled the link: %q", s)
	}
}

func TestLinkBoxLabel(t *testing.T) {
	none := func(string) string { return "" }
	host := func() (string, error) { return "pi-kitchen", nil }
	if got, want := linkBoxLabel(none, "machine-1", host), metricsBoxLabel(none, "machine-1"); got != want {
		t.Fatalf("with a machine ID: %q, want the agent's box label %q", got, want)
	}
	if got := linkBoxLabel(none, "", host); got != "pi-kitchen" {
		t.Fatalf("with no machine ID: %q, want the hostname", got)
	}
	failing := func() (string, error) { return "", errors.New("no hostname") }
	if got, want := linkBoxLabel(none, "", failing), metricsBoxLabel(none, ""); got != want || got == "" {
		t.Fatalf("with neither: %q, want %q", got, want)
	}
}

// linkFlakyReg fails HomeLinkApps on demand, on top of the real registry.
type linkFlakyReg struct {
	*registry.Registry
	failApps atomic.Bool
}

func (f *linkFlakyReg) HomeLinkApps() ([]registry.HomeLinkApp, error) {
	if f.failApps.Load() {
		return nil, errors.New("published set unreadable")
	}
	return f.Registry.HomeLinkApps()
}

// A known revocation (conn_gen moved on the link row) closes the connection
// even while the published set cannot be read.
func TestLinkRevocationDoesNotWaitOnAppSetRead(t *testing.T) {
	w := newLinkWorld(t, true, map[string]string{"shop": "shop", "blog": "blog"})
	flaky := &linkFlakyReg{Registry: w.homeReg}
	w.loopReg = flaky
	w.startLoop(t)
	w.waitConnected(t)
	sse := w.openSSE(t, "shop")

	flaky.failApps.Store(true)
	if ok, err := w.homeReg.DeleteHomeLinkApp("blog"); err != nil || !ok {
		t.Fatalf("DeleteHomeLinkApp = %v, %v", ok, err)
	}
	resumed := time.Now()
	w.reloadHome(t)
	linkEndsWithin(t, "shop's SSE response with the set unreadable", sse, resumed, linkWatch)

	flaky.failApps.Store(false)
	w.reloadHome(t)
	w.waitConnected(t)
	linkWait(t, "shop after the set reads again", func() bool {
		resp, body := w.via(t, "GET", "shop", "/", nil, "")
		return resp.StatusCode == http.StatusOK && body == "shop"
	})
}

// linkStateRec records SetHomeLinkState calls and nothing else.
type linkStateRec struct {
	*registry.Registry
	mu     sync.Mutex
	states []string
}

func (r *linkStateRec) SetHomeLinkState(s string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.states = append(r.states, s)
	return nil
}

// Only the run the loop holds now may record the state: a replaced run's
// late report is dropped.
func TestLinkStateOnlyFromTheCurrentRun(t *testing.T) {
	rec := &linkStateRec{}
	l := &linkLoopState{d: linkLoopDeps{reg: rec, logf: t.Logf}}
	old, cur := &linkRun{id: "aaaaaaaaaaaa", cancel: func() {}}, &linkRun{id: "bbbbbbbbbbbb", cancel: func() {}}
	l.cur = cur
	l.reportState(old, registry.HomeLinkReconnecting)
	l.reportState(cur, registry.HomeLinkConnected)
	l.stop("test", linkStopIdle)
	l.reportState(cur, registry.HomeLinkReconnecting)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if got := strings.Join(rec.states, ","); got != "connected," {
		t.Fatalf("states written %q, want connected then the stop's empty state", got)
	}
}

// A loop that stops its run without a replacement records "".
func TestLinkStopClearsState(t *testing.T) {
	w := newLinkedWorld(t, nil)
	linkWait(t, "state connected", func() bool {
		l, err := w.homeReg.HomeLink()
		return err == nil && l.State == registry.HomeLinkConnected
	})
	w.stopLoop()
	if l, err := w.homeReg.HomeLink(); err != nil || l.State != "" {
		t.Fatalf("after the loop stopped: %+v, %v; want state empty", l, err)
	}
}

// linkVisitor is an HTTP client whose connections leave from local address
// ip, so the hub observes that address as the visitor's.
func linkVisitor(ip string) *http.Client {
	d := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(ip)}}
	return &http.Client{Timeout: 10 * time.Second,
		Transport:     &http.Transport{DialContext: d.DialContext},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func linkVisit(t *testing.T, c *http.Client, base, method, host, path string, hdr http.Header, body string) int {
	t.Helper()
	req, err := http.NewRequest(method, base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	for k, vs := range hdr {
		req.Header[k] = vs
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s%s: %v", method, host, path, err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

// The app sees each linked visitor's own address, and the password gate
// counts each visitor's attempts on its own. On ordinary ingress a forged
// X-Forwarded-For changes nothing.
func TestLinkVisitorIdentity(t *testing.T) {
	w := newLinkedWorld(t, nil)
	a, b := linkVisitor("127.0.0.2"), linkVisitor("127.0.0.3")
	public := linkPublicHost("shop")
	// A client's own X-Forwarded-For never survives the hub.
	forged := http.Header{"X-Forwarded-For": {"203.0.113.9"}}
	if code := linkVisit(t, a, w.hubURL, "GET", public, "/hello", forged, ""); code != http.StatusOK {
		t.Fatalf("visitor a: %d", code)
	}
	if code := linkVisit(t, b, w.hubURL, "GET", public, "/hello", nil, ""); code != http.StatusOK {
		t.Fatalf("visitor b: %d", code)
	}
	seen := w.apps["shop"].requests()
	if len(seen) != 2 || seen[0].XFF != "127.0.0.2" || seen[1].XFF != "127.0.0.3" {
		t.Fatalf("shop saw X-Forwarded-For %+v; want 127.0.0.2 then 127.0.0.3", seen)
	}

	hash, err := gate.Hash("shop-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.homeReg.SetGate(linkHomeHost("shop"), hash, ""); err != nil {
		t.Fatal(err)
	}
	w.reloadHome(t)
	wrong := url.Values{"password": {"not-the-password"}, "next": {"/"}}.Encode()
	form := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}
	login := func(c *http.Client, base, host string, hdr http.Header) int {
		h := http.Header{}
		for k, v := range form {
			h[k] = v
		}
		for k, v := range hdr {
			h[k] = v
		}
		return linkVisit(t, c, base, "POST", host, gate.LoginPath, h, wrong)
	}
	for i := 0; i < 10; i++ {
		if code := login(a, w.hubURL, public, nil); code != http.StatusUnauthorized {
			t.Fatalf("visitor a attempt %d: %d, want 401", i+1, code)
		}
	}
	if code := login(a, w.hubURL, public, nil); code != http.StatusTooManyRequests {
		t.Fatalf("visitor a's 11th attempt: %d, want 429", code)
	}
	if code := login(a, w.hubURL, public, forged); code != http.StatusTooManyRequests {
		t.Fatalf("visitor a with a forged X-Forwarded-For: %d, want 429 still", code)
	}
	if code := login(b, w.hubURL, public, nil); code != http.StatusUnauthorized {
		t.Fatalf("visitor b after a was refused: %d, want its own 401", code)
	}

	// Ordinary ingress: one bucket for the connection's address, whatever
	// X-Forwarded-For says.
	tail := linkVisitor("127.0.0.4")
	for i := 0; i < 10; i++ {
		hdr := http.Header{"X-Forwarded-For": {fmt.Sprintf("198.51.100.%d", i+1)}}
		if code := login(tail, w.tailnet, linkHomeHost("shop"), hdr); code != http.StatusUnauthorized {
			t.Fatalf("tailnet attempt %d: %d, want 401", i+1, code)
		}
	}
	if code := login(tail, w.tailnet, linkHomeHost("shop"), http.Header{"X-Forwarded-For": {"198.51.100.99"}}); code != http.StatusTooManyRequests {
		t.Fatalf("tailnet 11th attempt with a new forged X-Forwarded-For: %d, want 429", code)
	}
}

// linkStallReg can hold SetHomeLinkState (as a SQLite writer holding the
// lock would) and fail ClaimHomeLink, on top of the real registry.
type linkStallReg struct {
	*registry.Registry
	stall     atomic.Bool
	release   chan struct{}
	stalled   atomic.Int32
	failClaim atomic.Bool
}

func (r *linkStallReg) SetHomeLinkState(s string) error {
	if r.stall.Load() {
		r.stalled.Add(1)
		<-r.release
	}
	return r.Registry.SetHomeLinkState(s)
}

func (r *linkStallReg) ClaimHomeLink(label string) (bool, error) {
	if r.failClaim.Load() {
		return false, errors.New("claim failed")
	}
	return r.Registry.ClaimHomeLink(label)
}

func newLinkStallWorld(t *testing.T) (*linkWorld, *linkStallReg) {
	t.Helper()
	w := newLinkWorld(t, true, map[string]string{"shop": "shop", "blog": "blog"})
	stall := &linkStallReg{Registry: w.homeReg, release: make(chan struct{})}
	w.loopReg = stall
	w.startLoop(t)
	// Runs before the loop's own cleanup (LIFO), so a held write lets go.
	t.Cleanup(func() { close(stall.release) })
	w.waitConnected(t)
	linkWait(t, "state connected", func() bool {
		l, err := w.homeReg.HomeLink()
		return err == nil && l.State == registry.HomeLinkConnected
	})
	return w, stall
}

// A revocation cancels the run even while state writes cannot complete.
func TestLinkRevocationDoesNotWaitOnStateWrite(t *testing.T) {
	w, stall := newLinkStallWorld(t)
	sse := w.openSSE(t, "shop")
	stall.stall.Store(true)
	if ok, err := w.homeReg.DeleteHomeLinkApp("blog"); err != nil || !ok {
		t.Fatalf("DeleteHomeLinkApp = %v, %v", ok, err)
	}
	resumed := time.Now()
	w.reloadHome(t)
	linkEndsWithin(t, "shop's SSE response with state writes held", sse, resumed, linkWatch)
	// The loop's state write can come just after the revocation closes the
	// stream (a fast run): wait for it to arrive and be held, so the test
	// still proves a held write never kept the revocation waiting.
	linkWait(t, "a state write held", func() bool { return stall.stalled.Load() > 0 })
}

// A link replaced by another (new ID, unclaimed) closes the old link's
// connection even while the claim fails.
func TestLinkReplacedDoesNotWaitOnClaim(t *testing.T) {
	w, stall := newLinkStallWorld(t)
	sse := w.openSSE(t, "shop")
	stall.failClaim.Store(true)
	if err := w.homeReg.PutHomeLink(registry.HomeLink{ID: "ba9876543210", ServingURL: "https://console.example.com",
		TunnelURL: w.hubURL, Token: "other-token", Account: linkServingAcct, AppsDomain: "apps.example.com"}); err != nil {
		t.Fatal(err)
	}
	resumed := time.Now()
	w.reloadHome(t)
	linkEndsWithin(t, "the old link's SSE response with the claim failing", sse, resumed, linkWatch)
	if l, err := w.homeReg.HomeLink(); err != nil || l.ID != "ba9876543210" || l.BoxLabel != "" {
		t.Fatalf("HomeLink = %+v, %v; want the new link, unclaimed", l, err)
	}
}

// linkBreakHomeReloads makes every later Reload of the home edge fail, as an
// unrelated registry read failing would (its alias table is renamed away),
// and checks that it does. The link loop reads none of that table.
func (w *linkWorld) linkBreakHomeReloads(t *testing.T) {
	t.Helper()
	db, err := sql.Open("sqlite", w.homePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`ALTER TABLE route_aliases RENAME TO route_aliases_away`); err != nil {
		t.Fatal(err)
	}
	if err := w.home.Reload(); err == nil {
		t.Fatal("the home edge still reloads: the test would prove nothing")
	}
}

// A committed revocation ends the open streams within the loop's own watch
// while every home edge reload keeps failing (Astra final review, Critical
// 1): the loop's pass must not wait on a successful reload.
func TestLinkRevocationDoesNotWaitOnReload(t *testing.T) {
	for _, tc := range []struct {
		name   string
		revoke func(t *testing.T, w *linkWorld)
	}{
		{"unpublish", func(t *testing.T, w *linkWorld) {
			if ok, err := w.homeReg.DeleteHomeLinkApp("shop"); err != nil || !ok {
				t.Fatalf("DeleteHomeLinkApp = %v, %v", ok, err)
			}
		}},
		{"unlink", func(t *testing.T, w *linkWorld) {
			if err := w.homeReg.DeleteHomeLink(); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newLinkedWorld(t, map[string]string{"shop": "shop", "blog": "blog"})
			sse := w.openSSE(t, "shop")
			ws := w.openWS(t, "shop")
			w.linkBreakHomeReloads(t)
			// Whenever the loop's watch timer started, it fires within one
			// interval of the revocation.
			tc.revoke(t, w)
			revoked := time.Now()
			// Reloads keep being tried, and keep failing.
			stop := make(chan struct{})
			done := make(chan struct{})
			go func() {
				defer close(done)
				for {
					select {
					case <-stop:
						return
					case <-time.After(200 * time.Millisecond):
					}
					if err := w.home.Reload(); err == nil {
						t.Error("a home reload succeeded")
					}
				}
			}()
			defer func() { close(stop); <-done }()
			bound := linkWatch + time.Second // one watch, plus the cancel
			linkEndsWithin(t, "shop's SSE response with reloads failing", sse, revoked, bound)
			linkEndsWithin(t, "shop's WebSocket with reloads failing", ws, revoked, bound)
			if resp, body := w.via(t, "GET", "shop", "/after", nil, ""); resp.StatusCode == http.StatusOK {
				t.Fatalf("shop answered after the revocation: %d %q", resp.StatusCode, body)
			}
		})
	}
}

// A link's connection reaches only its own link's publications (Astra final
// review, Critical 2): the handler built for link A, still serving after the
// home replaced A with link B, finds none of B's published names, whatever
// they are called, while B's own handler does.
func TestLinkHandlerBoundToItsLink(t *testing.T) {
	w := newLinkWorld(t, true, map[string]string{"shop": "shop"})
	var served []edge.LinkedTarget
	serve := func(rw http.ResponseWriter, r *http.Request, want edge.LinkedTarget) {
		served = append(served, want)
		rw.WriteHeader(http.StatusOK)
	}
	ask := func(h linkHandler, name string) (int, string) {
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set(tunnelclient.LinkAppHeader, name)
		req.Header.Set("X-Forwarded-Host", linkPublicHost(name))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	const linkB = "ba9876543210"
	a := linkHandler{reg: w.homeReg, linkID: linkE2EID, serve: serve}
	b := linkHandler{reg: w.homeReg, linkID: linkB, serve: serve}
	if code, body := ask(a, "shop"); code != http.StatusOK || len(served) != 1 {
		t.Fatalf("link A's own publication: %d %q", code, body)
	}

	// The home replaces A with B, which publishes shop again (another app)
	// and admin: A's connection has not been closed yet.
	if err := w.homeReg.PutHomeLink(registry.HomeLink{ID: linkB, ServingURL: "https://console.example.com",
		TunnelURL: w.hubURL, Token: "other-token", Account: linkServingAcct, AppsDomain: "apps.example.com"}); err != nil {
		t.Fatal(err)
	}
	w.publish(t, "shop", "blog")
	w.publish(t, "admin", "admin")
	for _, name := range []string{"shop", "admin"} {
		if code, body := ask(a, name); code != http.StatusNotFound || !strings.Contains(body, deckLD50) {
			t.Fatalf("link A's connection asking for B's %s: %d %q, want 404 %q", name, code, body, deckLD50)
		}
	}
	if len(served) != 1 {
		t.Fatalf("link A's connection reached link B's publications: %+v", served[1:])
	}
	if code, _ := ask(b, "admin"); code != http.StatusOK || len(served) != 2 || served[1].App != "admin" {
		t.Fatalf("link B's own publication: %d, served %+v", code, served)
	}
}
