package edge

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

const probeOp = "0123456789abcdef0123456789abcdef"

// probeBox is a fake box responder: it answers only its own fleet, label
// and op, the way internal/host's managedProber does, and counts what it
// was asked. edit, when set, changes its reply (a misbehaving box).
type probeBox struct {
	fleet, label string
	calls        atomic.Int32
	edit         func(*managedboot.ProbeReply)
}

func (p *probeBox) Respond(_ context.Context, req managedboot.ProbeRequest) (managedboot.ProbeReply, error) {
	p.calls.Add(1)
	if req.Fleet != p.fleet || req.Label != p.label || req.Op != probeOp {
		return managedboot.ProbeReply{}, ErrManagedProbeNotMine
	}
	r := managedboot.ProbeReply{Fleet: req.Fleet, Label: req.Label, Op: req.Op, Nonce: req.Nonce,
		Storage: managedboot.ProbeStorage{OK: true, KeyID: "AKIAEXAMPLEEXAMPLE01"}}
	if p.edit != nil {
		p.edit(&r)
	}
	return r, nil
}

// probeRig is a hub edge with a mesh key and fleet "shop" (box-a, box-b),
// and box edges that dial it as their own channels.
type probeRig struct {
	t       *testing.T
	hub     *Edge
	tunnels *TunnelHub
	url     string
	host    string
	key     []byte
	seen    map[string]*atomic.Int32 // every request each box was handed
	boxes   map[string]*probeBox
	stops   []func()
}

func newProbeRig(t *testing.T, routes ...registry.Route) *probeRig {
	t.Helper()
	reg := openReg(t)
	if err := reg.UpsertFleet(registry.Fleet{Name: "shop", Account: "abc", Bucket: "shop-data"}); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"box-a", "box-b"} {
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: "shop", Label: label, TokenHash: sha256Hex("tok-" + label), Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, rt := range routes {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	hub := NewTunnelHub(u.Hostname(), nil)
	e.EnableTunnels(hub)
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	s := meshTestStore(t)
	if err := mintMeshKey(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	m := newHomeMap(s, "hub")
	refreshHomeMap(t, m)
	e.homes.Store(m)
	key, _ := m.meshKeys()
	g := &probeRig{t: t, hub: e, tunnels: hub, url: srv.URL, host: u.Hostname(), key: key,
		seen: map[string]*atomic.Int32{}, boxes: map[string]*probeBox{}}
	t.Cleanup(func() {
		for _, stop := range g.stops {
			stop()
		}
	})
	return g
}

// connect dials label as a managed box: a real Edge carrying the fake
// responder through WithManagedProbe, served over the production tunnel
// client loop.
func (g *probeRig) connect(label string) *probeBox {
	g.t.Helper()
	box, err := New(openReg(g.t), nil)
	if err != nil {
		g.t.Fatal(err)
	}
	p := &probeBox{fleet: "shop", label: label}
	WithManagedProbe(p)(box)
	g.boxes[label] = p
	return g.connectHandler(label, box)
}

// connectHandler dials label with h as the box's handler.
func (g *probeRig) connectHandler(label string, h http.Handler) *probeBox {
	g.t.Helper()
	n := new(atomic.Int32)
	g.seen[label] = n
	g.stops = append(g.stops, startFakeRemoteHost(g.t, g.url, "shop/"+label, "tok-"+label, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		h.ServeHTTP(w, r)
	})))
	waitForTunnelState(g.t, g.tunnels, "shop/"+label, "connected", e2eReconnectBound)
	return g.boxes[label]
}

func (g *probeRig) seenBy(label string) int32 {
	if n := g.seen[label]; n != nil {
		return n.Load()
	}
	return 0
}

func probeRequest(t *testing.T, label string) (managedboot.ProbeRequest, []byte) {
	t.Helper()
	n, err := managedboot.NewProbeNonce()
	if err != nil {
		t.Fatal(err)
	}
	req := managedboot.ProbeRequest{Fleet: "shop", Label: label, Op: probeOp, Nonce: n, Storage: true}
	body, err := managedboot.EncodeProbeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	return req, body
}

// post sends body to the hub's probe door with auth (none when "").
func (g *probeRig) post(method, host, auth string, body []byte) *http.Response {
	g.t.Helper()
	req, err := http.NewRequest(method, g.url+fleetProbePath, bytes.NewReader(body))
	if err != nil {
		g.t.Fatal(err)
	}
	req.Host = host
	if auth != "" {
		req.Header.Set(fleetProbeAuthHeader, auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func (g *probeRig) probe(label string) (managedboot.ProbeRequest, *http.Response) {
	req, body := probeRequest(g.t, label)
	return req, g.post(http.MethodPost, g.host, signFleetProbe(g.key, req.Channel(), body, time.Now()), body)
}

func readAll(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestFleetProbeExactChannel (review focus 5): the hub sends a probe down
// the channel the request names and no other. With the target dark and a
// sibling connected the hub answers 503 and the sibling sees nothing; a
// connected target gets the only request; a box answers only a probe naming
// its own fleet, label and op; a reply that echoes another box or nonce is
// never relayed as a pass.
func TestFleetProbeExactChannel(t *testing.T) {
	g := newProbeRig(t)
	g.connect("box-b")

	_, resp := g.probe("box-a")
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get(fleetProbeChannelHeader) != "" {
		t.Fatalf("dark target: %d %v", resp.StatusCode, resp.Header)
	}
	if g.seenBy("box-b") != 0 || g.boxes["box-b"].calls.Load() != 0 {
		t.Fatal("the probe for a dark box-a reached its sibling box-b")
	}

	a := g.connect("box-a")
	req, resp := g.probe("box-a")
	raw := readAll(t, resp)
	if resp.StatusCode != http.StatusOK || resp.Header.Get(fleetProbeChannelHeader) != "shop/box-a" {
		t.Fatalf("connected target: %d %v %s", resp.StatusCode, resp.Header, raw)
	}
	reply, err := managedboot.ParseProbeReply(raw)
	if err != nil || !reply.Echoes(req) {
		t.Fatalf("reply %s: %v", raw, err)
	}
	if a.calls.Load() != 1 || g.seenBy("box-a") != 1 || g.seenBy("box-b") != 0 {
		t.Fatalf("calls: a=%d seen a=%d b=%d", a.calls.Load(), g.seenBy("box-a"), g.seenBy("box-b"))
	}

	// A request that reaches a box naming another box, fleet or op (a
	// misrouted request) is a 404 from the box, whatever it names.
	box, _ := New(openReg(t), nil)
	WithManagedProbe(a)(box)
	for name, edit := range map[string]func(*managedboot.ProbeRequest){
		"other label": func(r *managedboot.ProbeRequest) { r.Label = "box-b" },
		"other fleet": func(r *managedboot.ProbeRequest) { r.Fleet = "other" },
		"other op":    func(r *managedboot.ProbeRequest) { r.Op = strings.Repeat("f", 32) },
	} {
		r, _ := probeRequest(t, "box-a")
		edit(&r)
		body, _ := managedboot.EncodeProbeRequest(r)
		w := serveMarked(box, body, true)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: box answered %d", name, w.Code)
		}
	}

	// A box that echoes another label or another nonce: the hub relays no
	// pass and no channel attestation.
	for name, edit := range map[string]func(*managedboot.ProbeReply){
		"another label": func(r *managedboot.ProbeReply) { r.Label = "box-b" },
		"another nonce": func(r *managedboot.ProbeReply) { r.Nonce = strings.Repeat("0", 64) },
	} {
		a.edit = edit
		_, resp := g.probe("box-a")
		if resp.StatusCode == http.StatusOK || resp.Header.Get(fleetProbeChannelHeader) != "" {
			t.Errorf("%s: hub relayed %d %v", name, resp.StatusCode, resp.Header)
		}
	}
	if g.seenBy("box-b") != 0 {
		t.Fatal("a probe reached the sibling")
	}
}

// serveMarked hands body to h as a tunnelled managed-probe request, as the
// box's tunnel client would (marked, header set when withHeader).
func serveMarked(h http.Handler, body []byte, withHeader bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "https://tunnel.example"+managedProbePath, bytes.NewReader(body))
	if withHeader {
		r.Header.Set(tunnelclient.ManagedProbeHeader, "1")
	}
	w := httptest.NewRecorder()
	tunnelclient.Mark(h).ServeHTTP(w, r)
	return w
}

// TestFleetProbeAuth: every bad MAC is the identical 401 before any channel
// lookup; a signature under the rotation successor is accepted; the door is
// a POST on the hub's host only; the probe markers are scrubbed from every
// other request; and a fleet box cannot read the mesh key through the store
// door.
func TestFleetProbeAuth(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "managed=%q channel=%q", r.Header.Get(tunnelclient.ManagedProbeHeader), r.Header.Get(fleetProbeChannelHeader))
	}))
	t.Cleanup(backend.Close)
	g := newProbeRig(t,
		registry.Route{Host: "local.example", Kind: "service", Addr: backend.Listener.Addr().String(), Status: "ready"},
		registry.Route{Host: "app.example", Kind: "instance", Status: "ready", Region: registry.PlacementTarget("shop"), FleetBox: "box-b"},
		registry.Route{Host: "console.example", App: "console", Unit: "console.service", Kind: "service", Addr: backend.Listener.Addr().String(), Status: "ready"},
	)
	a := g.connect("box-a")
	req, body := probeRequest(t, "box-a")
	now := time.Now()
	otherKey := bytes.Repeat([]byte{7}, 32)
	altered := bytes.Replace(body, []byte(req.Nonce), []byte(strings.Repeat("e", 64)), 1)
	good := signFleetProbe(g.key, req.Channel(), body, now)
	ts, sig, _ := strings.Cut(good, ":")
	cases := []struct {
		name, auth string
		body       []byte
	}{
		{"missing", "", body},
		{"garbled", "not-a-mac", body},
		{"no timestamp", ":" + sig, body},
		{"bad hex", ts + ":zz" + sig[2:], body},
		{"expired", signFleetProbe(g.key, req.Channel(), body, now.Add(-31*time.Second)), body},
		{"future", signFleetProbe(g.key, req.Channel(), body, now.Add(31*time.Second)), body},
		{"wrong key", signFleetProbe(otherKey, req.Channel(), body, now), body},
		{"wrong channel", signFleetProbe(g.key, "shop/box-b", body, now), body},
		{"altered body", good, altered},
		{"hop mac", signHop(g.key, req.Channel(), now), body},
		{"burst mac", signBurstNotice(g.key, req.Channel(), now, body), body},
		{"not json", signFleetProbe(g.key, req.Channel(), []byte("{"), now), []byte("{")},
	}
	type shape struct {
		code int
		hdr  string
		body string
	}
	var want *shape
	for _, c := range cases {
		resp := g.post(http.MethodPost, g.host, c.auth, c.body)
		got := shape{resp.StatusCode, fmt.Sprint(resp.Header.Get("Content-Type"), resp.Header.Get(fleetProbeChannelHeader), resp.Header.Get("Cache-Control")), string(readAll(t, resp))}
		if got.code != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401", c.name, got.code)
		}
		if want == nil {
			want = &got
		} else if got != *want {
			t.Errorf("%s: %+v differs from %+v", c.name, got, *want)
		}
	}
	if a.calls.Load() != 0 || g.seenBy("box-a") != 0 {
		t.Fatal("an unauthenticated probe reached the box")
	}
	// Two auth headers are refused too.
	r2, _ := http.NewRequest(http.MethodPost, g.url+fleetProbePath, bytes.NewReader(body))
	r2.Host = g.host
	r2.Header.Add(fleetProbeAuthHeader, good)
	r2.Header.Add(fleetProbeAuthHeader, good)
	if resp, err := http.DefaultClient.Do(r2); err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("two auth headers: %v %v", resp, err)
	}

	// The rotation successor: once mirrored, a signature under either key
	// verifies.
	next := bytes.Repeat([]byte{9}, 32)
	m := g.hub.homes.Load()
	m.keyMu.Lock()
	m.keyNext = []byte(hex.EncodeToString(next))
	m.keyMu.Unlock()
	cur, nxt := m.meshKeys()
	for name, key := range map[string][]byte{"next": nxt, "current": cur} {
		req, body := probeRequest(t, "box-a")
		resp := g.post(http.MethodPost, g.host, signFleetProbe(key, req.Channel(), body, time.Now()), body)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s key: %d", name, resp.StatusCode)
		}
	}
	if got := SignFleetProbe(cur, nxt, "shop/box-a", body, now); got != signFleetProbe(nxt, "shop/box-a", body, now) {
		t.Error("SignFleetProbe does not prefer the rotation successor")
	}
	if SignFleetProbe(nil, nil, "shop/box-a", body, now) != "" {
		t.Error("signed with no key")
	}

	// GET, and any other host, never reach the door.
	before := a.calls.Load()
	auth := signFleetProbe(cur, req.Channel(), body, time.Now())
	if resp := g.post(http.MethodGet, g.host, auth, nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET: %d", resp.StatusCode)
	}
	if resp := g.post(http.MethodPost, "other.example", auth, body); resp.StatusCode != http.StatusNotFound {
		t.Errorf("another host: %d", resp.StatusCode)
	}
	if a.calls.Load() != before {
		t.Fatal("GET or another host reached the box")
	}

	// The probe markers never ride ordinary traffic: not to a local
	// upstream, not down a fleet channel, and a visitor cannot make a box
	// answer a probe.
	b := g.connect("box-b")
	visit := func(host, path string) string {
		r, _ := http.NewRequest(http.MethodPost, g.url+path, strings.NewReader(string(body)))
		r.Host = host
		r.Header.Set(tunnelclient.ManagedProbeHeader, "1")
		r.Header.Set(fleetProbeChannelHeader, "shop/box-b")
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return fmt.Sprint(resp.StatusCode, " ", string(readAll(t, resp)))
	}
	if got := visit("local.example", "/"); got != `200 managed="" channel=""` {
		t.Errorf("local upstream saw %s", got)
	}
	// The reserved replica-console door on the hub's own name forwards to
	// the local console before the ordinary scrub would run: the markers
	// are gone by then too.
	if got := visit(g.host, "/api/fleet/replicas/a/app/h/coordinator"); got != `200 managed="" channel=""` {
		t.Errorf("replica console saw %s", got)
	}
	if got := visit("app.example", managedProbePath); !strings.HasPrefix(got, "404") || b.calls.Load() != 0 {
		t.Errorf("a visitor's probe on a fleet route: %s, responder calls %d", got, b.calls.Load())
	}

	// A fleet box's token reads no mesh key through the store door.
	d, store := newTestDoor(t)
	seedObject(t, store, meshKeyKey, "fake-mesh-shared-secret")
	if w := doorDo(d, "GET", "/store/o/"+meshKeyKey, "", nil); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "fake-mesh") {
		t.Fatalf("mesh key through the door: %d", w.Code)
	}
}

// TestFleetProbeBounds: the hub bounds what it reads and waits for, relays
// nothing but a clean 200 with an exact echo, attests the channel it used,
// and never tries another channel after a failure.
func TestFleetProbeBounds(t *testing.T) {
	restore := fleetProbeTimeout
	fleetProbeTimeout = 300 * time.Millisecond
	t.Cleanup(func() { fleetProbeTimeout = restore })
	g := newProbeRig(t)
	b := g.connect("box-b")

	// An oversize request is refused before the MAC or any channel.
	req, _ := probeRequest(t, "box-a")
	big := []byte(strings.Replace(mustEncode(t, req), `"storage":true`, `"storage":true`+strings.Repeat(" ", managedboot.MaxProbeRequest), 1))
	if resp := g.post(http.MethodPost, g.host, signFleetProbe(g.key, req.Channel(), big, time.Now()), big); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("oversize request: %d", resp.StatusCode)
	}

	var mode atomic.Value
	var release sync.Once
	stall := make(chan struct{})
	t.Cleanup(func() { release.Do(func() { close(stall) }) })
	g.connectHandler("box-a", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		req, _ := managedboot.ParseProbeRequest(raw)
		echo, _ := managedboot.EncodeProbeReply(managedboot.ProbeReply{Fleet: req.Fleet, Label: req.Label, Op: req.Op, Nonce: req.Nonce})
		switch mode.Load().(string) {
		case "ok":
			w.Write(echo)
		case "huge":
			w.Write(append(echo, bytes.Repeat([]byte(" "), managedboot.MaxProbeReply)...))
		case "redirect":
			http.Redirect(w, r, "https://elsewhere.example/", http.StatusFound)
		case "error":
			w.WriteHeader(http.StatusInternalServerError)
			w.Write(echo)
		case "slow":
			select {
			case <-stall:
			case <-r.Context().Done():
			}
		case "reset":
			panic(http.ErrAbortHandler)
		case "garbage":
			w.Write([]byte(`{"fleet":"shop"}`))
		}
	}))
	for _, m := range []string{"huge", "redirect", "error", "slow", "reset", "garbage"} {
		mode.Store(m)
		before := g.seenBy("box-a")
		start := time.Now()
		_, resp := g.probe("box-a")
		readAll(t, resp)
		if resp.StatusCode == http.StatusOK || resp.Header.Get(fleetProbeChannelHeader) != "" {
			t.Errorf("%s: relayed %d %v", m, resp.StatusCode, resp.Header)
		}
		if m == "slow" && time.Since(start) > 5*time.Second {
			t.Errorf("slow box held the hub %s", time.Since(start))
		}
		if g.seenBy("box-a") != before+1 {
			t.Errorf("%s: box-a saw %d requests, want exactly one (no retry)", m, g.seenBy("box-a")-before)
		}
	}
	release.Do(func() { close(stall) })
	if g.seenBy("box-b") != 0 || b.calls.Load() != 0 {
		t.Fatal("a failed probe was retried on the sibling")
	}
	mode.Store("ok")
	_, resp := g.probe("box-a")
	if resp.StatusCode != http.StatusOK || resp.Header.Get(fleetProbeChannelHeader) != "shop/box-a" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("clean answer: %d %v", resp.StatusCode, resp.Header)
	}
}

func mustEncode(t *testing.T, r managedboot.ProbeRequest) string {
	t.Helper()
	b, err := managedboot.EncodeProbeRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestManagedProbeEdgeBranch: the box branch answers only a tunnelled POST
// carrying the marker, before any route or admission; a box without a
// responder (BYO) leaves the path to ordinary routing; a busy responder is
// a 503 and an oversize body is refused unread by the responder.
func TestManagedProbeEdgeBranch(t *testing.T) {
	p := &probeBox{fleet: "shop", label: "box-a"}
	box, err := New(openReg(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	WithManagedProbe(p)(box)
	box.admission = closedAdmission{}
	_, body := probeRequest(t, "box-a")
	if w := serveMarked(box, body, true); w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("joining box with no routes: %d %s", w.Code, w.Body)
	}
	if w := serveMarked(box, body, false); w.Code != http.StatusNotFound {
		t.Fatalf("no marker header: %d", w.Code)
	}
	unmarked := httptest.NewRequest(http.MethodPost, "https://tunnel.example"+managedProbePath, bytes.NewReader(body))
	unmarked.Header.Set(tunnelclient.ManagedProbeHeader, "1")
	w := httptest.NewRecorder()
	box.ServeHTTP(w, unmarked)
	if w.Code != http.StatusNotFound {
		t.Fatalf("not from the tunnel: %d", w.Code)
	}
	get := httptest.NewRequest(http.MethodGet, "https://tunnel.example"+managedProbePath, nil)
	get.Header.Set(tunnelclient.ManagedProbeHeader, "1")
	w = httptest.NewRecorder()
	tunnelclient.Mark(box).ServeHTTP(w, get)
	if w.Code != http.StatusNotFound {
		t.Fatalf("GET: %d", w.Code)
	}
	calls := p.calls.Load()
	if w := serveMarked(box, append(body, bytes.Repeat([]byte(" "), managedboot.MaxProbeRequest)...), true); w.Code != http.StatusNotFound || p.calls.Load() != calls {
		t.Fatalf("oversize: %d, responder calls %d", w.Code, p.calls.Load()-calls)
	}
	busy := &busyBox{}
	WithManagedProbe(busy)(box)
	if w := serveMarked(box, body, true); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("busy: %d", w.Code)
	}
	byo, _ := New(openReg(t), nil)
	if w := serveMarked(byo, body, true); w.Code == http.StatusOK {
		t.Fatalf("a BYO box answered a probe: %d", w.Code)
	}
	if WithManagedProbe(nil) == nil {
		t.Fatal("WithManagedProbe(nil) is nil")
	}
}

type busyBox struct{}

func (busyBox) Respond(context.Context, managedboot.ProbeRequest) (managedboot.ProbeReply, error) {
	return managedboot.ProbeReply{}, ErrManagedProbeBusy
}

// closedAdmission refuses all tenant work, as a joining managed box does.
type closedAdmission struct{}

func (closedAdmission) TenantAdmitted() bool                      { return false }
func (closedAdmission) TenantAdmissionStarting() bool             { return true }
func (closedAdmission) TenantAdmissionExempt(registry.Route) bool { return false }

// TestFleetProbeReplay (fix round 1, Fable P3-2): a verified probe is taken
// once. Its exact copy, and the same copy with the hex in capitals, get
// the bad-signature 401 inside the window and never reach the box; a fresh
// probe still passes.
func TestFleetProbeReplay(t *testing.T) {
	g := newProbeRig(t)
	a := g.connect("box-a")
	req, body := probeRequest(t, "box-a")
	auth := signFleetProbe(g.key, req.Channel(), body, time.Now())
	if resp := g.post(http.MethodPost, g.host, auth, body); resp.StatusCode != http.StatusOK {
		t.Fatalf("first: %d", resp.StatusCode)
	}
	for name, h := range map[string]string{"copy": auth, "capitals": strings.ToUpper(auth)} {
		resp := g.post(http.MethodPost, g.host, h, body)
		if resp.StatusCode != http.StatusUnauthorized || len(readAll(t, resp)) != 0 || resp.Header.Get(fleetProbeChannelHeader) != "" {
			t.Errorf("%s: %d", name, resp.StatusCode)
		}
	}
	if a.calls.Load() != 1 {
		t.Fatalf("the replay reached the box: %d calls", a.calls.Load())
	}
	if _, resp := g.probe("box-a"); resp.StatusCode != http.StatusOK || a.calls.Load() != 2 {
		t.Fatalf("fresh probe: %d", resp.StatusCode)
	}
	var r fleetProbeReplays
	now := time.Now()
	if !r.add("x", now) || r.add("x", now.Add(59*time.Second)) || !r.add("x", now.Add(61*time.Second)) {
		t.Fatal("the seen-set does not hold a signature for its window only")
	}
}
