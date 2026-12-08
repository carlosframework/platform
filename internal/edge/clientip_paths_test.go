package edge

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/clientip"
	"github.com/carlosframework/platform/internal/doorkey"
	"github.com/carlosframework/platform/internal/registry"
)

// #1791: no header that claims a visitor's address reaches an app, on any
// path, except CF-Connecting-IP and True-Client-IP for an app that opted
// in. The platform's own forwarding (X-Forwarded-For on a hop and from a
// hub) is untouched.

const (
	ipApp      = "site"
	ipHost     = "ip.example.com"
	ipForged   = "6.6.6.6"
	ipOptIn    = `{"schema":1,"headers":[],"paths":[],"cdn_client_ip":true}`
	ipOptInOff = `{"schema":1,"headers":[],"paths":[]}`
)

// ipClaims is every claim header in its own and its underscore spelling,
// the underscore spellings of the platform's forwarding headers, and a
// client Forwarded, all forged; plus one ordinary header that must pass.
func ipClaims() http.Header {
	h := http.Header{"Accept-Language": {"ga"}, "Forwarded": {"for=" + ipForged}}
	for _, n := range clientip.Headers {
		h[n] = []string{ipForged}
		h[strings.ReplaceAll(n, "-", "_")] = []string{ipForged}
	}
	for _, n := range []string{"X_Forwarded_For", "x_forwarded_host", "X_Forwarded-Proto"} {
		h[n] = []string{ipForged}
	}
	return h
}

// ipLeft is every key of h that still claims an address, other than the
// CDN pair's hyphen spelling when keepCDN: what the table forbids.
func ipLeft(h http.Header, keepCDN bool) []string {
	var left []string
	for k, vv := range h {
		f := strings.ToLower(strings.ReplaceAll(k, "_", "-"))
		claim := f == "forwarded" && slices.Contains(vv, "for="+ipForged)
		for _, n := range clientip.Headers {
			claim = claim || f == strings.ToLower(n)
		}
		if strings.Contains(k, "_") && strings.HasPrefix(f, "x-forwarded-") {
			claim = true
		}
		if claim && keepCDN && !strings.Contains(k, "_") && (f == "cf-connecting-ip" || f == "true-client-ip") {
			continue
		}
		if claim {
			left = append(left, k)
		}
	}
	slices.Sort(left)
	return left
}

// wantClaims checks what an app (or the next leg) was handed.
func wantClaims(t *testing.T, what string, h http.Header, keepCDN bool) {
	t.Helper()
	if left := ipLeft(h, keepCDN); len(left) != 0 {
		t.Errorf("%s: claim headers reached it: %v", what, left)
	}
	if h.Get("Accept-Language") != "ga" {
		t.Errorf("%s: an ordinary header was lost: %v", what, h)
	}
	for _, n := range []string{"CF-Connecting-IP", "True-Client-IP"} {
		got := false
		for k, vv := range h {
			got = got || strings.EqualFold(k, n) && slices.Contains(vv, ipForged)
		}
		if got != keepCDN {
			t.Errorf("%s: %s present = %v, want %v (%v)", what, n, got, keepCDN, h)
		}
	}
}

// ipEdge is an edge over reg serving ipHost from a recording app, the
// route owned by rulesAcct/ipApp. rules, when not "", is the app's
// edge-rules row and arms the rules.
func ipEdge(t *testing.T, rules string) (*Edge, *doorUpstream, *registry.Registry) {
	t.Helper()
	appSrv, seen := newDoorUpstream(t, "ok")
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: ipHost, Kind: "service", Addr: appSrv.Listener.Addr().String(), Status: "ready", Account: rulesAcct, App: ipApp}); err != nil {
		t.Fatal(err)
	}
	if rules != "" {
		setRules(t, reg, ipApp, rules)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	if rules != "" {
		e.EnableEdgeRules(nil)
	}
	return e, seen, reg
}

// ipSend sends ipClaims (plus extra) to host at srvURL and wants a 200.
func ipSend(t *testing.T, srvURL, host string, extra http.Header) {
	t.Helper()
	h := ipClaims()
	for k, v := range extra {
		h[k] = v
	}
	resp, body := rulesDo(t, srvURL, http.MethodGet, host, "/", h)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s: status %d %q", host, resp.StatusCode, body)
	}
}

// The public path: a visitor straight to the box that serves the app.
func TestClientIPPublicPath(t *testing.T) {
	for _, c := range []struct {
		name  string
		rules string
		keep  bool
	}{
		{"rules unarmed", "", false},
		{"opt-in off", ipOptInOff, false},
		{"opt-in on", ipOptIn, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, seen, _ := ipEdge(t, c.rules)
			srv := httptest.NewServer(e)
			t.Cleanup(srv.Close)
			ipSend(t, srv.URL, ipHost, nil)
			_, hdr, _ := seen.seen()
			wantClaims(t, "app", hdr, c.keep)
			if got := hdr.Get("X-Forwarded-For"); got != "127.0.0.1" {
				t.Errorf("app saw X-Forwarded-For %q, want the edge's own (127.0.0.1)", got)
			}
		})
	}
}

// The hop path, receiving side: a verified backhaul hop keeps its chain
// (the platform's header) and loses every claim, the CDN pair included
// even for an app that opted in: only a request the CDN sent to this box
// directly counts (#1791 R3).
func TestClientIPVerifiedHop(t *testing.T) {
	for _, c := range []struct {
		name  string
		rules string
		keep  bool
	}{
		{"opt-in off", ipOptInOff, false},
		{"opt-in on: a hop-delivered pair is never released", ipOptIn, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, seen, _ := ipEdge(t, c.rules)
			s := meshTestStore(t)
			if err := mintMeshKey(context.Background(), s); err != nil {
				t.Fatal(err)
			}
			m := newHomeMap(s, "annie")
			refreshHomeMap(t, m)
			e.homes.Store(m)
			key, _ := m.meshKeys()
			srv := httptest.NewServer(e)
			t.Cleanup(srv.Close)
			ipSend(t, srv.URL, ipHost, http.Header{
				hopHeader:         {"1"},
				hopAuthHeader:     {signHop(key, ipHost, time.Now())},
				"X-Forwarded-For": {"203.0.113.9"},
			})
			_, hdr, _ := seen.seen()
			wantClaims(t, "app behind a hop", hdr, c.keep)
			if got := hdr.Get("X-Forwarded-For"); got != "203.0.113.9" {
				t.Errorf("app saw X-Forwarded-For %q, want the hop's chain 203.0.113.9", got)
			}
		})
	}
}

// The hop path, sending side, and every other Rewrite leg: what each
// hands the next leg. Arrival sets the CDN pair aside; edgeRulesAdmit
// releases it (releaseCDN) only for an app that opted in. An app leg keeps
// it only when released; no leg to another box (a backhaul hop, a tunnel,
// a link) carries it, and nor does the replica console (#1791 R2 cut, R3).
func TestClientIPRewriteLegs(t *testing.T) {
	hop := backhaulProxy(ipHost, "203.0.113.1", "b", "auth", "", false, http.DefaultTransport, func(string, string) {})
	link := linkProxy("l1", ipApp, NewTunnelHub("hub.test", nil))
	for _, c := range []struct {
		name     string
		rewrite  func(*httputil.ProxyRequest)
		released bool
		keep     bool
	}{
		{"backhaul hop", hop.Rewrite, false, false},
		{"tunnel leg", tunnelRewrite, false, false},
		{"tunnel leg, released", tunnelRewrite, true, false},
		{"app leg", unixProxy("/nonexistent").Rewrite, false, false},
		{"app leg, released", unixProxy("/nonexistent").Rewrite, true, true},
		{"link leg, released", link.Rewrite, true, false},
		{"replica console", replicaConsoleProxy("console", nil, false).(*httputil.ReverseProxy).Rewrite, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := httptest.NewRequest(http.MethodGet, "http://"+ipHost+"/", nil)
			in.Header = ipClaims()
			in = stripArrivingClaims(in)
			if c.released {
				releaseCDN(in)
			}
			// As ReverseProxy hands Rewrite the outbound request: these
			// four already deleted.
			out := in.Clone(in.Context())
			for _, n := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
				out.Header.Del(n)
			}
			c.rewrite(&httputil.ProxyRequest{In: in, Out: out})
			wantClaims(t, c.name, out.Header, c.keep)
		})
	}
}

// Arrival leaves no claim on the header, the CDN pair included: every
// stage before edgeRulesAdmit, and every app that did not opt in, reads a
// header without it (the response cache's Vary among them).
func TestClientIPArrivalSetsTheCDNPairAside(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "http://"+ipHost+"/", nil)
	r.Header = ipClaims()
	// Forwarded in its real spelling is the platform's: every proxy's
	// Rewrite path rewrites it (and acceptHop drops an unverified one), so
	// arrival leaves it.
	r.Header.Del("Forwarded")
	r = stripArrivingClaims(r)
	wantClaims(t, "header after arrival", r.Header, false)
	s := cdnStashFrom(r.Context())
	if s == nil || s.pair.Get("Cf-Connecting-Ip") != ipForged || s.pair.Get("True-Client-Ip") != ipForged || len(s.pair) != 2 {
		t.Fatalf("stash = %+v, want exactly the hyphen-spelled pair", s)
	}
	if cdnReleased(r.Context()) {
		t.Fatal("arrival released the pair")
	}
	releaseCDN(r)
	wantClaims(t, "header after release", r.Header, true)
	if !cdnReleased(r.Context()) {
		t.Fatal("releaseCDN did not mark the stash")
	}
}

// The tunnel path end to end: a hub in front of a box. The app sees the
// client the hub saw (#1348) and none of the claims.
func TestClientIPTunnel(t *testing.T) {
	appSrv, seen := newDoorUpstream(t, "ok")
	boxReg := openReg(t)
	if err := boxReg.Upsert(registry.Route{Host: ipHost, Kind: "service", Addr: appSrv.Listener.Addr().String(), Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	box, err := New(boxReg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(box.probers.Stop)
	hubReg := tunnelRoute(t, registry.Route{Host: ipHost, Kind: "instance", Status: "ready", Tunnel: "pi-box"})
	hub, err := New(hubReg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.probers.Stop)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == ipHost {
			r.RemoteAddr = hubSeenClient + ":40000"
		}
		hub.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	th := NewTunnelHub(u.Hostname(), map[string]string{"pi-box": "sekrit"})
	hub.EnableTunnels(th)
	if err := hub.Reload(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(startFakeRemoteHost(t, srv.URL, "pi-box", "sekrit", box))
	waitForTunnelState(t, th, "pi-box", "connected", e2eReconnectBound)

	ipSend(t, srv.URL, ipHost, nil)
	_, hdr, _ := seen.seen()
	wantClaims(t, "app behind a tunnel", hdr, false)
	if got := hdr.Get("X-Forwarded-For"); got != hubSeenClient {
		t.Errorf("app saw X-Forwarded-For %q, want the client the hub saw (%s)", got, hubSeenClient)
	}
}

// The door: a box-local caller is never a CDN, so nothing is kept even
// for an app that opted in.
func TestClientIPDoor(t *testing.T) {
	s := newDoorScene(t)
	reg := s.e.reg
	for _, app := range []string{"titogo", "other"} {
		setRules(t, reg, app, ipOptIn)
	}
	s.e.EnableEdgeRules(nil)
	req := httptest.NewRequest(http.MethodGet, "http://"+doorOwnHost+"/", nil)
	req.RemoteAddr = "@"
	req.Header = ipClaims()
	req.Header.Set(doorkey.Header, s.key)
	rec := httptest.NewRecorder()
	s.e.serveDoor(rec, req)
	wantServed(t, rec, doorOwnBody, "door request")
	_, hdr, _ := s.own.seen()
	wantClaims(t, "app behind the door", hdr, false)
}

// The same-box path: a hairpin connection is a local process, and has no
// right to any address claim, the CDN pair included.
func TestClientIPHairpin(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "http://"+ipHost+"/", nil)
	r.Header = ipClaims()
	r = r.WithContext(context.WithValue(r.Context(), hairpinContextKey{}, "203.0.113.5"))
	normalizeHairpin(r)
	wantClaims(t, "hairpin request", r.Header, false)
}

// Trailers carry no claim either: declared ones go on arrival, and the
// values that only arrive at EOF go then.
func TestClientIPTrailers(t *testing.T) {
	const raw = "POST / HTTP/1.1\r\nHost: " + ipHost + "\r\nTransfer-Encoding: chunked\r\nTrailer: Client-IP, x_real_ip, CF-Connecting-IP, X-Other\r\n\r\n" +
		"4\r\nbody\r\n0\r\nClient-IP: " + ipForged + "\r\nx_real_ip: " + ipForged + "\r\nCF-Connecting-IP: " + ipForged + "\r\nX-Other: preserved\r\n\r\n"
	r, err := http.ReadRequest(bufio.NewReader(strings.NewReader(raw)))
	if err != nil {
		t.Fatal(err)
	}
	r = stripArrivingClaims(r)
	if left := ipLeft(r.Trailer, false); len(left) != 0 {
		t.Errorf("declared trailers kept claims: %v", left)
	}
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		t.Fatal(err)
	}
	if left := ipLeft(r.Trailer, false); len(left) != 0 {
		t.Errorf("trailers at EOF kept claims: %v", left)
	}
	if r.Trailer.Get("X-Other") != "preserved" {
		t.Errorf("an ordinary trailer was lost: %v", r.Trailer)
	}
}

// A CDN field the request's Connection header nominates is not set aside:
// the reverse proxy drops it before Rewrite, so the app never sees it and
// a cache must not key on it either (#1791 R2).
func TestClientIPConnectionNominatedCDNFieldIsNotKept(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "http://"+ipHost+"/", nil)
	r.Header.Set("Connection", "keep-alive, CF-Connecting-IP")
	r.Header.Set("CF-Connecting-IP", ipForged)
	r.Header.Set("True-Client-IP", ipForged)
	r = stripArrivingClaims(r)
	releaseCDN(r)
	if got := r.Header.Get("CF-Connecting-IP"); got != "" {
		t.Errorf("a Connection-nominated CF-Connecting-IP was kept: %q", got)
	}
	if got := r.Header.Get("True-Client-IP"); got != ipForged {
		t.Errorf("True-Client-IP = %q, want it kept for an opted-in app", got)
	}
}

// An early refusal of an Expect: 100-continue upload reaches the client at
// once: arrival wraps the body of a copy, never of the server's own
// request, so net/http still sees its unread expect-continue reader and
// closes instead of draining an upload it never asked for (#1791 R3).
func TestClientIPEarlyRefusalOfAnExpectContinueUpload(t *testing.T) {
	e, _, _ := ipEdge(t, `{"schema":1,"headers":[],"paths":["/private"]}`)
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	c, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "POST /private/upload HTTP/1.1\r\nHost: %s\r\nContent-Length: 1000000\r\nExpect: 100-continue\r\nClient-IP: %s\r\n\r\n", ipHost, ipForged)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(c)
	for {
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("no final answer to the refused upload: %v", err)
		}
		if resp.StatusCode == http.StatusContinue {
			continue
		}
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("status %d, want the private path's 404", resp.StatusCode)
		}
		return
	}
}

// Undeclared trailers: with no Trailer header, net/http's request starts
// with a nil trailer map and installs the received one on its own request
// at EOF, not on arrival's copy. The scrub must look there (#1791 census).
func TestClientIPUndeclaredTrailers(t *testing.T) {
	const raw = "POST / HTTP/1.1\r\nHost: " + ipHost + "\r\nTransfer-Encoding: chunked\r\n\r\n" +
		"4\r\nbody\r\n0\r\nClient-IP: " + ipForged + "\r\nx_real_ip: " + ipForged + "\r\nX-Other: preserved\r\n\r\n"
	orig, err := http.ReadRequest(bufio.NewReader(strings.NewReader(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if orig.Trailer != nil {
		t.Fatalf("precondition: an undeclared trailer map starts nil, got %v", orig.Trailer)
	}
	r := stripArrivingClaims(orig)
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		t.Fatal(err)
	}
	if left := ipLeft(orig.Trailer, false); len(left) != 0 {
		t.Errorf("trailers at EOF kept claims: %v", left)
	}
	if orig.Trailer.Get("X-Other") != "preserved" {
		t.Errorf("an ordinary trailer was lost: %v", orig.Trailer)
	}
}

// trailerRecorder is a TCP app that reads each request's body to EOF and
// records the trailers it was handed.
func trailerRecorder(t *testing.T) (*httptest.Server, func() (int, http.Header)) {
	t.Helper()
	var mu sync.Mutex
	var n int
	var tr http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		n++
		tr = r.Trailer.Clone()
		mu.Unlock()
		io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)
	return srv, func() (int, http.Header) {
		mu.Lock()
		defer mu.Unlock()
		return n, tr.Clone()
	}
}

// trailerPost sends one chunked POST over a raw connection to addr, with
// extra request headers, the given Trailer declaration (none if "") and
// a Client-IP and an X-Other trailer, and wants a 200.
func trailerPost(t *testing.T, addr, host, extra, declare string) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	decl := ""
	if declare != "" {
		decl = "Trailer: " + declare + "\r\n"
	}
	fmt.Fprintf(c, "POST / HTTP/1.1\r\nHost: %s\r\n%sTransfer-Encoding: chunked\r\n%s\r\n4\r\nbody\r\n0\r\nClient-IP: %s\r\nX-Other: preserved\r\n\r\n", host, extra, decl, ipForged)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s: status %d, want 200", host, resp.StatusCode)
	}
}

// The trailer invariant, end to end through real servers (#1791 census):
// no client address claim trailer reaches the app, whether it was
// declared, not declared, or sent beside a declared ordinary trailer. On
// the public path and through the door, whose handler copies the request
// before ServeHTTP.
func TestClientIPTrailersNeverReachTheApp(t *testing.T) {
	cases := []struct{ name, declare string }{
		{"declared", "Client-IP, X-Other"},
		{"undeclared", ""},
		{"mixed: X-Other declared, Client-IP not", "X-Other"},
	}
	t.Run("public", func(t *testing.T) {
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				app, seen := trailerRecorder(t)
				reg := openReg(t)
				if err := reg.Upsert(registry.Route{Host: ipHost, Kind: "service", Addr: app.Listener.Addr().String(), Status: "ready"}); err != nil {
					t.Fatal(err)
				}
				e, err := New(reg, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(e.probers.Stop)
				srv := httptest.NewServer(e)
				t.Cleanup(srv.Close)
				trailerPost(t, srv.Listener.Addr().String(), ipHost, "", c.declare)
				n, tr := seen()
				if n != 1 {
					t.Fatalf("app hits %d, want 1", n)
				}
				if left := ipLeft(tr, false); len(left) != 0 {
					t.Errorf("the app received claim trailers: %v", left)
				}
				if c.declare != "" && tr == nil {
					t.Errorf("no trailer reached the app at all (%v): the declared case proves nothing", tr)
				}
			})
		}
	})
	t.Run("door", func(t *testing.T) {
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				s := newDoorScene(t)
				app, seen := trailerRecorder(t)
				const host = "trailers.own.test"
				if err := s.e.reg.Upsert(registry.Route{Host: host, Kind: "service", Status: "ready", Addr: app.Listener.Addr().String(), Account: "bae", App: "titogo"}); err != nil {
					t.Fatal(err)
				}
				if err := s.e.Reload(); err != nil {
					t.Fatal(err)
				}
				srv := httptest.NewServer(http.HandlerFunc(s.e.serveDoor))
				t.Cleanup(srv.Close)
				trailerPost(t, srv.Listener.Addr().String(), host, doorkey.Header+": "+s.key+"\r\n", c.declare)
				n, tr := seen()
				if n != 1 {
					t.Fatalf("app hits %d, want 1", n)
				}
				if left := ipLeft(tr, false); len(left) != 0 {
					t.Errorf("the app received claim trailers through the door: %v", left)
				}
				if c.declare != "" && tr == nil {
					t.Errorf("no trailer reached the app at all (%v): the declared case proves nothing", tr)
				}
			})
		}
	})
}
