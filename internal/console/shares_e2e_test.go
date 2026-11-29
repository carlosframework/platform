package console

// Public shares, the integrated lifecycle witness (plan Task 6b, spec §11):
// the console fixture's real doors and registry, a real hub (edge.New on
// that registry, armed as the hub), and share.Run with share.Handler in front
// of a loopback server, dialing the hub with the credential the door minted.
// Every way a share ends is driven here against live traffic.

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/share"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

type shareScene struct {
	fx      *consoleFixture
	hub     *edge.Edge
	tunnels *edge.TunnelHub
	hubURL  string
	person  string
	target  share.Target
}

// echoTarget answers GETs with its path and echoes after an upgrade.
func echoTarget(w http.ResponseWriter, r *http.Request) {
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		rw.Flush()
		io.Copy(conn, rw)
		return
	}
	io.WriteString(w, "target:"+r.URL.Path)
}

func newShareScene(t *testing.T) *shareScene {
	t.Helper()
	fx := newLinkFixture(t, "127.0.0.1")
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	hub, err := edge.New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	t.Setenv("CARLOS_TUNNEL_HOST", u.Hostname())
	t.Setenv("CARLOS_FLEET", "")
	tunnels := edge.NewTunnelHub(u.Hostname(), nil)
	hub.EnableTunnels(tunnels)
	if err := hub.Reload(); err != nil {
		t.Fatal(err)
	}
	backend := httptest.NewServer(http.HandlerFunc(echoTarget))
	t.Cleanup(backend.Close)
	target, err := share.ParseTarget(strings.TrimPrefix(backend.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	return &shareScene{fx: fx, hub: hub, tunnels: tunnels, hubURL: srv.URL, target: target,
		person: cliToken(t, fx, "paul@keymail.dev", "code-"+t.Name())}
}

func (s *shareScene) reload(t *testing.T) {
	t.Helper()
	if err := s.hub.Reload(); err != nil {
		t.Fatal(err)
	}
}

// get is one public GET for host through the hub.
func (s *shareScene) get(t *testing.T, host, path string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", s.hubURL+path, nil)
	req.Host = host
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// sceneConsole is share.Console over the fixture's real doors; Publish
// reloads the hub after the registry write, as the hub's watcher would.
type sceneConsole struct {
	t *testing.T
	s *shareScene
}

func (c sceneConsole) do(method, path, token, body string) (int, string) {
	status, _, out := rawReq(c.t, method, c.s.fx.ts.URL+path, token, body)
	return status, out
}

func (c sceneConsole) MintShare(ctx context.Context, name string) (share.Grant, error) {
	body, _ := json.Marshal(map[string]string{"name": name})
	status, out := c.do(http.MethodPost, "/api/cli/shares/"+c.s.fx.sqid, c.s.person, string(body))
	var g share.Grant
	if status != http.StatusCreated || json.Unmarshal([]byte(out), &g) != nil {
		c.t.Errorf("mint = %d %s", status, out)
	}
	c.s.fx.srv.linkFirstSyncs.Wait()
	c.s.reload(c.t)
	return g, nil
}

func (c sceneConsole) PublishShare(ctx context.Context, g share.Grant) (string, error) {
	status, out := c.do(http.MethodPost, "/api/link/publications", g.Token, `{"app":"`+g.Name+`"}`)
	if status != http.StatusCreated {
		c.t.Errorf("publish = %d %s", status, out)
	}
	c.s.reload(c.t)
	var m map[string]string
	_ = json.Unmarshal([]byte(out), &m)
	return m["url"], nil
}

func (c sceneConsole) ShareLive(ctx context.Context, g share.Grant) error {
	if status, _ := c.do(http.MethodGet, "/api/link", g.Token, ""); status == http.StatusUnauthorized {
		return share.ErrStopped
	}
	return nil
}

func (c sceneConsole) StopShare(ctx context.Context, g share.Grant) share.StopResult {
	status, _ := c.do(http.MethodDelete, "/api/link", g.Token, "")
	c.s.reload(c.t)
	switch status {
	case http.StatusNoContent, http.StatusAccepted:
		return share.StopConfirmed
	case http.StatusUnauthorized:
		return share.StopElsewhere
	}
	return share.StopUnconfirmed
}

// running is one share.Run in the scene, serving.
type running struct {
	g      share.Grant
	host   string
	cancel context.CancelFunc
	tick   chan time.Time
	done   chan share.Result
}

func (s *shareScene) start(t *testing.T, name string) *running {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{cancel: cancel, tick: make(chan time.Time), done: make(chan share.Result, 1)}
	ready := make(chan share.Grant, 1)
	go func() {
		res, err := share.Run(ctx, sceneConsole{t, s}, s.target, name,
			share.Events{Ready: func(_ string, g share.Grant) { ready <- g }, Logf: t.Logf},
			share.Options{URL: s.hubURL, Tick: r.tick, Now: hourlyClock()})
		if err != nil {
			t.Errorf("run: %v", err)
		}
		r.done <- res
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.done:
		case <-time.After(10 * time.Second):
		}
	})
	select {
	case r.g = <-ready:
	case <-time.After(15 * time.Second):
		t.Fatal("the share never became ready")
	}
	r.host = r.g.Name + "." + s.fx.sqid + ".apps.example.com"
	if status, body := s.get(t, r.host, "/hello"); status != http.StatusOK || body != "target:/hello" {
		t.Fatalf("GET through the hub = %d %q", status, body)
	}
	return r
}

// hourlyClock moves an hour on every read, so each status tick the test
// sends passes Run's once-a-minute guard.
func hourlyClock() func() time.Time {
	var n atomic.Int64
	return func() time.Time { return time.Now().Add(time.Duration(n.Add(1)) * time.Hour) }
}

// gone asserts host no longer reaches the target.
func (s *shareScene) gone(t *testing.T, host string) {
	t.Helper()
	if status, body := s.get(t, host, "/hello"); status == http.StatusOK || body == "target:/hello" {
		t.Fatalf("%s still serves: %d %q", host, status, body)
	}
}

// endsElsewhere drives one status check and expects Run to end with
// EndedElsewhere.
func (r *running) endsElsewhere(t *testing.T) {
	t.Helper()
	// The cut channel makes the loop redial, and a redial may already have
	// checked and ended Run; otherwise the tick drives the check.
	var res share.Result
	select {
	case r.tick <- time.Now():
		select {
		case res = <-r.done:
		case <-time.After(10 * time.Second):
			t.Fatal("Run did not end after the status check")
		}
	case res = <-r.done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run neither took the status tick nor ended")
	}
	if res.Outcome != share.EndedElsewhere {
		t.Fatalf("result = %+v, want EndedElsewhere", res)
	}
}

func TestShareLifecycleCtrlC(t *testing.T) {
	s := newShareScene(t)
	r := s.start(t, "demo")

	u, _ := url.Parse(s.hubURL)
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	io.WriteString(conn, "GET /cable HTTP/1.1\r\nHost: "+r.host+"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n")
	br := bufio.NewReader(conn)
	if up, err := http.ReadResponse(br, nil); err != nil || up.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade through the hub = %v %v", up, err)
	}
	io.WriteString(conn, "ping")
	got := make([]byte, 4)
	if _, err := io.ReadFull(br, got); err != nil || string(got) != "ping" {
		t.Fatalf("echo = %q %v", got, err)
	}
	conn.Close()

	r.cancel()
	res := <-r.done
	if res.Outcome != share.EndedHere || res.Stop != share.StopConfirmed {
		t.Fatalf("Ctrl-C result = %+v", res)
	}
	s.gone(t, r.host)
}

func TestShareLifecycleOperatorStop(t *testing.T) {
	s := newShareScene(t)
	r := s.start(t, "")
	status, _, body := rawReq(t, http.MethodPost, s.fx.ts.URL+"/api/cli/system/shares/stop", s.person, `{"host":"`+r.host+`"}`)
	if status != http.StatusOK {
		t.Fatalf("operator stop = %d %s", status, body)
	}
	s.reload(t)
	s.gone(t, r.host)
	r.endsElsewhere(t)
}

func TestShareLifecycleOwnerUnlink(t *testing.T) {
	s := newShareScene(t)
	r := s.start(t, "")
	status, _, body := rawReq(t, http.MethodDelete, s.fx.ts.URL+"/api/cli/links/"+s.fx.sqid+"/"+r.g.LinkID, s.person, "")
	if status != http.StatusNoContent {
		t.Fatalf("owner unlink = %d %s", status, body)
	}
	s.reload(t)
	s.gone(t, r.host)
	r.endsElsewhere(t)
}

func TestShareLifecycleExpiryWhileServing(t *testing.T) {
	s := newShareScene(t)
	r := s.start(t, "")
	if err := s.fx.srv.shareSweep(t.Context(), r.g.ExpiresAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	s.reload(t)
	s.gone(t, r.host)
	r.endsElsewhere(t)
}

func TestShareLifecycleLostCLI(t *testing.T) {
	s := newShareScene(t)
	c := sceneConsole{t, s}
	g, _ := c.MintShare(t.Context(), "")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tunnelclient.Loop(ctx, tunnelclient.Config{URL: s.hubURL, Name: g.Channel, Token: g.Token,
			Handler: share.Handler(g.Name, s.target, t.Logf), Logf: t.Logf})
	}()
	waitHubState(t, s.tunnels, g.Channel, "connected")
	c.PublishShare(t.Context(), g)
	host := g.Name + "." + s.fx.sqid + ".apps.example.com"
	if status, body := s.get(t, host, "/hello"); status != http.StatusOK || body != "target:/hello" {
		t.Fatalf("GET through the hub = %d %q", status, body)
	}
	cancel() // lost: no DELETE /api/link
	<-done
	waitHubState(t, s.tunnels, g.Channel, "")
	status, _ := s.get(t, host, "/hello")
	if status != http.StatusServiceUnavailable {
		t.Fatalf("a lost share's link = %d, want the offline page's 503", status)
	}
	if err := s.fx.srv.shareSweep(t.Context(), g.ExpiresAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	s.reload(t)
	if status, _ := s.get(t, host, "/hello"); status == http.StatusServiceUnavailable || status == http.StatusOK {
		t.Fatalf("an expired lost share = %d, want no route", status)
	}
}
