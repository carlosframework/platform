package edge

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// replicaDrainAdmission is a box's tenant admission that its shutdown closes, as
// the activator's is: from then on the box's edge answers every tenant
// request 503 (AdmissionUnavailableResponse). Drill 3's box-2 answered its
// 9 the same way, with the activator's stopped-wake 503.
type replicaDrainAdmission struct{ closed atomic.Bool }

func (a *replicaDrainAdmission) TenantAdmitted() bool          { return !a.closed.Load() }
func (a *replicaDrainAdmission) TenantAdmissionStarting() bool { return false }
func (a *replicaDrainAdmission) CloseTenantAdmission()         { a.closed.Store(true) }

// replicaDrainBox is one fleet box: a real Edge serving shop.example.com from a
// local backend, behind the production tunnel loop with its drain wired
// to the edge's shutdown start, as the agent wires it.
type replicaDrainBox struct {
	label       string
	edge        *Edge
	admission   *replicaDrainAdmission
	reached     atomic.Int32 // requests that reached the box's edge over the tunnel
	reachedPost atomic.Int32 // the POSTs among them
	backend     atomic.Int32 // requests that reached the app
	cancel      context.CancelFunc
	done        chan struct{}
	finish      chan struct{} // releases /slow?id=finish
	release     sync.Once
	inflight    chan string // /slow ids that reached the app
}

func newReplicaDrainBox(t *testing.T, hubURL, label, token string, drains bool, act *replicaGapActivator, genAct *replicaGenActivator) *replicaDrainBox {
	t.Helper()
	b := &replicaDrainBox{label: label, admission: &replicaDrainAdmission{}, done: make(chan struct{}), finish: make(chan struct{}), inflight: make(chan string, 8)}
	appHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/written" && label == "box-00" {
			// The app reads the request, then drops the connection
			// without an answer (TestReplicaDialWrittenIsNotRefused).
			io.ReadAll(r.Body)
			b.backend.Add(1)
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				conn.Close()
			}
			return
		}
		b.backend.Add(1)
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/slow" && label == "box-00" {
			id := r.URL.Query().Get("id")
			b.inflight <- id
			switch id {
			case "finish":
				<-b.finish
			default:
				<-r.Context().Done()
				return
			}
		}
		io.WriteString(w, label+" "+r.Method+" "+string(body))
	})
	reg := openReg(t)
	var e *Edge
	var err error
	if genAct != nil {
		// An instance with generations on: the edge reaches it through
		// appSocketProxy, the real genRoundTripper and dial hold.
		sock := filepath.Join(genSockDir(t), "g1.sock")
		genAct.sock, genAct.handler = sock, appHandler
		genAct.app = startGenApp(t, sock, appHandler)
		genAct.switchTo("shop.example.com", GenInfo{Socket: sock, N: 1, Build: "v1"})
		row := registry.Route{Host: "shop.example.com", Kind: "instance", Status: "ready", Account: "bab", App: "shop", Stateless: true, Socket: sock}
		if !genAct.singleCopy {
			// The box's own row for a two-copy set (ManyCopies).
			row.Region, row.FleetBoxes, row.Copies, row.ReplicaRevision, row.ReplicaIncarnation = "fleet/pi", `["box-00","box-01"]`, 2, 1, "life"
		}
		if err := reg.Upsert(row); err != nil {
			t.Fatal(err)
		}
		e, err = New(reg, genAct)
	} else if act == nil {
		app := httptest.NewServer(appHandler)
		t.Cleanup(app.Close)
		if err := reg.Upsert(registry.Route{Host: "shop.example.com", Kind: "service", Status: "ready", Addr: strings.TrimPrefix(app.URL, "http://")}); err != nil {
			t.Fatal(err)
		}
		e, err = New(reg, nil)
		if err == nil {
			WithHAAdmission(b.admission)(e)
		}
	} else {
		// An activator-owned instance on a unix socket, as a fleet box
		// runs one; act stands in for the activator (replicaGapActivator).
		dir, derr := os.MkdirTemp("", "app")
		if derr != nil {
			t.Fatal(derr)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		ln, lerr := net.Listen("unix", filepath.Join(dir, "app.sock"))
		if lerr != nil {
			t.Fatal(lerr)
		}
		app := &http.Server{Handler: appHandler}
		go app.Serve(ln)
		act.app = app
		t.Cleanup(func() { app.Close() })
		if err := reg.Upsert(registry.Route{Host: "shop.example.com", Kind: "instance", Status: "ready", Account: "bab", App: "shop", Stateless: true, Socket: filepath.Join(dir, "app.sock")}); err != nil {
			t.Fatal(err)
		}
		e, err = New(reg, act)
	}
	if err != nil {
		t.Fatal(err)
	}
	// Before the app closes (cleanups run last first): a failed run must
	// not leave the parked request holding it open.
	t.Cleanup(b.releaseFinish)
	t.Cleanup(e.probers.Stop)
	b.edge = e
	drain := make(chan struct{})
	var once sync.Once
	WithShutdownStarted(func(time.Time) { once.Do(func() { close(drain) }) })(e)
	var loopDrain <-chan struct{}
	if drains {
		loopDrain = drain
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.reached.Add(1)
		if r.Method == http.MethodPost {
			b.reachedPost.Add(1)
		}
		e.ServeHTTP(w, r)
	})
	ctx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	go func() {
		defer close(b.done)
		tunnelclient.Loop(ctx, tunnelclient.Config{URL: hubURL, Name: "pi/" + label, Token: token, Handler: handler, Drain: loopDrain,
			Logf: func(string, ...any) {}})
	}()
	t.Cleanup(func() { cancel(); <-b.done })
	return b
}

// replicaDrainRig is a hub (a real Edge with its tunnel hub on one
// loopback listener) serving a two-copy set of shop.example.com on fleet
// pi, and its two boxes, registered with real fleet credentials.
func replicaDrainRig(t *testing.T, drains bool) (srvURL string, hub *TunnelHub, boxes [2]*replicaDrainBox) {
	t.Helper()
	r := newReplicaDrainRig(t, drainRigOpts{drains: drains})
	return r.url, r.hub, r.boxes
}

// drainRigOpts: drains wires each box's tunnel drain (R24); holdGoAway
// holds back, at the hub, every GOAWAY box-00 sends until hold.release
// (R26: streams cross the drain before the hub knows of it); act serves
// box-00's instance through that activator stand-in (R27).
type drainRigOpts struct {
	drains, holdGoAway bool
	act                *replicaGapActivator
	genAct             *replicaGenActivator
}

type drainRig struct {
	url   string
	hub   *TunnelHub
	edge  *Edge
	clock *replicaTestClock
	boxes [2]*replicaDrainBox
	hold  *goAwayHold
}

func newReplicaDrainRig(t *testing.T, opts drainRigOpts) *drainRig {
	t.Helper()
	rig := &drainRig{}
	reg := openReg(t)
	if err := reg.UpsertFleet(registry.Fleet{Name: "pi", Account: "bab", Bucket: "pi-data"}); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"box-00", "box-01"} {
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: "pi", Label: b, TokenHash: sha256Hex("tok-" + b), Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
	set := registry.Route{Host: "shop.example.com", Kind: registry.KindForward, Region: "fleet/pi", Account: "bab", App: "shop", Stateless: true,
		FleetBoxes: `["box-00","box-01"]`, Copies: 2, ReplicaRevision: 1, ReplicaIncarnation: "life"}
	if err := reg.PutForward(set); err != nil {
		t.Fatal(err)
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
	if opts.holdGoAway {
		hub.wrapConn = func(name string, c net.Conn) net.Conn {
			if name != "pi/box-00" {
				return c
			}
			rig.hold = newGoAwayHold(c)
			return rig.hold
		}
	}
	e.EnableTunnels(hub)
	clock := newReplicaTestClock()
	// The copies' health, without a box-side probe endpoint: a copy is
	// healthy while its channel can take a stream, as a real probe over
	// that channel would find.
	e.replicaProbes = newReplicaProber(hub, func(_ context.Context, channel, host string) (replicas.Copy, error) {
		if hub.replicaChannelLost(channel) {
			return replicas.Copy{}, io.ErrUnexpectedEOF
		}
		row, err := reg.Get(host)
		if err != nil {
			return replicas.Copy{}, err
		}
		return replicaTestCopy(*row, strings.TrimPrefix(channel, "pi/")), nil
	}, clock)
	t.Cleanup(e.stopReplicaProbes)
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	for i, label := range []string{"box-00", "box-01"} {
		var act *replicaGapActivator
		var genAct *replicaGenActivator
		if i == 0 {
			act, genAct = opts.act, opts.genAct
		}
		rig.boxes[i] = newReplicaDrainBox(t, srv.URL, label, "tok-"+label, opts.drains, act, genAct)
		waitForTunnelState(t, hub, "pi/"+label, "connected", 10*time.Second)
	}
	// The jobs started before the boxes connected; let each find its
	// channel and pass twice (#1833: a tick at a time, never over a probe
	// in flight).
	tickUntil(t, clock, "both copies live", func() bool { return len(e.replicaProbes.Live("shop.example.com")) == 2 })
	rig.url, rig.hub, rig.edge, rig.clock = srv.URL, hub, e, clock
	return rig
}

// relive brings every copy whose channel can take a stream back into the
// live set after a refusal ejected it: two passing probes.
func (r *drainRig) relive(t *testing.T) {
	t.Helper()
	tickUntil(t, r.clock, "both copies live again", func() bool { return len(r.edge.replicaProbes.Live("shop.example.com")) == 2 })
}

// goAwayHold is the hub's view of a box's tunnel with every GOAWAY frame
// held back until release, and every other frame delivered as it comes:
// the hub keeps sending new streams that cross the box's drain (R26).
type goAwayHold struct {
	net.Conn
	frames  chan []byte
	cur     []byte
	err     error
	held    atomic.Int32
	release chan struct{}
	once    sync.Once
}

func newGoAwayHold(c net.Conn) *goAwayHold {
	h := &goAwayHold{Conn: c, frames: make(chan []byte, 256), release: make(chan struct{})}
	// mu orders every send on frames, and its close, so a release after the
	// wire ended sends nothing.
	var mu sync.Mutex
	var stash [][]byte
	ended := false
	go func() {
		<-h.release
		mu.Lock()
		defer mu.Unlock()
		if !ended {
			for _, f := range stash {
				h.frames <- f
			}
		}
		stash = nil
	}()
	go func() {
		defer func() {
			mu.Lock()
			ended = true
			close(h.frames)
			mu.Unlock()
		}()
		for {
			hdr := make([]byte, 9)
			if _, err := io.ReadFull(c, hdr); err != nil {
				h.err = err
				return
			}
			f := make([]byte, 9+(int(hdr[0])<<16|int(hdr[1])<<8|int(hdr[2])))
			copy(f, hdr)
			if _, err := io.ReadFull(c, f[9:]); err != nil {
				h.err = err
				return
			}
			mu.Lock()
			held := false
			if f[3] == 0x7 {
				select {
				case <-h.release:
				default:
					stash = append(stash, f)
					h.held.Add(1)
					held = true
				}
			}
			if !held {
				h.frames <- f
			}
			mu.Unlock()
		}
	}()
	return h
}

func (h *goAwayHold) Read(p []byte) (int, error) {
	if len(h.cur) == 0 {
		f, ok := <-h.frames
		if !ok {
			if h.err == nil {
				return 0, io.EOF
			}
			return 0, h.err
		}
		h.cur = f
	}
	n := copy(p, h.cur)
	h.cur = h.cur[n:]
	return n, nil
}

func (h *goAwayHold) releaseGoAway() { h.once.Do(func() { close(h.release) }) }

// replicaGapActivator stands in for a fleet box's activator around a
// graceful stop, as drill 3's box-2 behaved: systemd stops the app's unit
// first (stopped: a stop the activator did not ask for), and the edge gets
// its SIGTERM a moment later. A request in that gap starts a wake that
// systemd will not run: it fails at once (failFast of them) or waits until
// the edge's shutdown closes admission. Either way it then fails before its
// proxy runs, and is refused through the one rule the real activator's
// serveWakeErrorBeforeApp calls, RefuseBeforeApp (StoppedOutside true).
// Before the stop it proxies straight to the app.
type replicaGapActivator struct {
	app       *http.Server
	stopped   atomic.Bool
	failFast  atomic.Int32
	parked    atomic.Int32
	refused   atomic.Int32
	answered  atomic.Int32
	closed    atomic.Bool
	closing   chan struct{}
	closeOnce sync.Once
}

func newReplicaGapActivator() *replicaGapActivator {
	return &replicaGapActivator{closing: make(chan struct{})}
}

// stopApp is systemd stopping the app's unit.
func (a *replicaGapActivator) stopApp() {
	a.stopped.Store(true)
	a.app.Close()
}

func (a *replicaGapActivator) ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) bool {
	if !a.stopped.Load() {
		proxy.ServeHTTP(w, r)
		return true
	}
	if a.failFast.Add(-1) < 0 {
		a.failFast.Add(1)
		a.parked.Add(1)
		select {
		case <-a.closing:
		case <-r.Context().Done():
			return true
		}
	}
	if RefuseBeforeApp(r, true) {
		a.refused.Add(1)
		return true
	}
	a.answered.Add(1)
	Unavailable(w, "wake-failed", "instance failed to wake", 5)
	return true
}
func (a *replicaGapActivator) RetireExcept(map[string]bool) {}
func (a *replicaGapActivator) AdmitHeldLeg(context.Context, registry.Route) (HeldLeg, error) {
	return nil, io.EOF
}
func (a *replicaGapActivator) HeldAdmissible(string) bool    { return false }
func (a *replicaGapActivator) SetHeldWakeHook(func(string))  {}
func (a *replicaGapActivator) TenantAdmitted() bool          { return !a.closed.Load() }
func (a *replicaGapActivator) TenantAdmissionStarting() bool { return false }
func (a *replicaGapActivator) CloseTenantAdmission() {
	a.closed.Store(true)
	a.closeOnce.Do(func() { close(a.closing) })
}

// drainDo sends one request for shop.example.com to the hub.
func drainDo(t *testing.T, srvURL, method, path, body string) (int, string) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, srvURL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "shop.example.com"
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp.StatusCode, string(b)
}

// TestReplicaBoxDrainRefusedAtTunnel is R24's witness through the real
// hub and box wiring (hub Edge and TunnelHub, fleet credentials from the
// registry, the production tunnel loop, box Edges): box-00 begins its
// graceful shutdown (edge.beginShutdown: the agent's drain hook, then
// closed tenant admission), and every new request, POSTs included, is
// served by box-01 with zero 503s; none of them reaches box-00's edge.
// Requests box-00 accepted before the drain: one finishes there; one POST
// cut by the box's exit is not repeated; one GET cut the same way is.
//
// Without the drain (drains=false, today's box) the same requests reach
// box-00's closed admission and come back 503, as drill 3's 9 did.
func TestReplicaBoxDrainRefusedAtTunnel(t *testing.T) {
	srvURL, hub, boxes := replicaDrainRig(t, true)
	b0, b1 := boxes[0], boxes[1]
	served := map[string]int{}
	for i := 0; i < 4; i++ {
		code, body := drainDo(t, srvURL, "GET", "/", "")
		if code != 200 {
			t.Fatalf("before the drain: %d %q", code, body)
		}
		served[strings.Fields(body)[0]]++
	}
	if served["box-00"] == 0 || served["box-01"] == 0 {
		t.Fatalf("both copies did not serve: %v", served)
	}

	// Accepted before the drain: three requests parked in box-00's app.
	// The hub picks copies in turn, and box-01 answers /slow at once, so
	// each is sent until box-00's app has it.
	type result struct {
		code int
		body string
	}
	results := map[string]chan result{}
	for _, c := range []struct{ id, method, body string }{{"finish", "POST", "f"}, {"cut-post", "POST", "c"}, {"cut-get", "GET", ""}} {
		for {
			ch := make(chan result, 1)
			go func(c struct{ id, method, body string }) {
				code, body := drainDo(t, srvURL, c.method, "/slow?id="+c.id, c.body)
				ch <- result{code, body}
			}(c)
			select {
			case got := <-b0.inflight:
				if got != c.id {
					t.Fatalf("box-00 got %q, want %q", got, c.id)
				}
				results[c.id] = ch
			case r := <-ch:
				if r.code != 200 || !strings.HasPrefix(r.body, "box-01 ") {
					t.Fatalf("%s on box-01: %d %q", c.id, r.code, r.body)
				}
				continue
			}
			break
		}
	}

	// box-00 begins its graceful shutdown.
	b0.edge.beginShutdown()
	replicaAwait(t, "the hub to read box-00's GOAWAY", func() bool {
		c := hub.channel("pi/box-00")
		return c != nil && c.cc.State().Closing
	})
	reachedBefore, b1Before := b0.reached.Load(), b1.backend.Load()
	var fives int
	for i := 0; i < 20; i++ {
		method, body := "POST", "drained"
		if i%2 == 1 {
			method, body = "GET", ""
		}
		code, got := drainDo(t, srvURL, method, "/", body)
		if code == http.StatusServiceUnavailable {
			fives++
		}
		if code != 200 || got != "box-01 "+method+" "+body {
			t.Errorf("during the drain: %s %d %q, want box-01", method, code, got)
		}
	}
	// TestReplicaBoxDrainRefusedAtTunnel
	if fives != 0 || b0.reached.Load() != reachedBefore || b1.backend.Load()-b1Before != 20 {
		t.Fatalf("drain: %d 503s, %d new requests reached box-00's edge, box-01 served %d of 20", fives, b0.reached.Load()-reachedBefore, b1.backend.Load()-b1Before)
	}

	// The accepted ones: one finishes on box-00, unrepeated.
	b0.releaseFinish()
	if r := <-results["finish"]; r.code != 200 || r.body != "box-00 POST f" {
		t.Fatalf("the accepted request did not finish on box-00: %d %q", r.code, r.body)
	}
	// box-00's process exits under the other two.
	b0.cancel()
	<-b0.done
	if r := <-results["cut-post"]; r.code != http.StatusBadGateway {
		t.Fatalf("an accepted POST cut by the box's exit: %d %q, want 502 and no repeat", r.code, r.body)
	}
	if r := <-results["cut-get"]; r.code != 200 || r.body != "box-01 GET " {
		t.Fatalf("an accepted GET cut by the box's exit: %d %q, want it repeated on box-01", r.code, r.body)
	}
	if n := b1.backend.Load() - b1Before - 20; n != 1 {
		t.Fatalf("box-01's app saw %d repeated requests, want 1 (the GET)", n)
	}
}

// TestReplicaBoxShutdownWithoutDrain is the witness's control: the same
// rig with today's box (no tunnel drain). New requests during box-00's
// shutdown reach its edge and get its 503, which the hub may not retry.
func TestReplicaBoxShutdownWithoutDrain(t *testing.T) {
	srvURL, _, boxes := replicaDrainRig(t, false)
	boxes[0].edge.beginShutdown()
	var fives int
	for i := 0; i < 10; i++ {
		if code, _ := drainDo(t, srvURL, "POST", "/", "x"); code == http.StatusServiceUnavailable {
			fives++
		}
	}
	if fives == 0 {
		t.Fatal("a box shutting down without the drain answered no 503: the control no longer models drill 3")
	}
}

func (b *replicaDrainBox) releaseFinish() { b.release.Do(func() { close(b.finish) }) }

// drainResult is one request's answer.
type drainResult struct {
	method, body string
	code         int
	got          string
}

// drainAsync sends method with body for shop.example.com in the
// background, its answer on the returned channel.
func drainAsync(t *testing.T, srvURL, method, path, body string) <-chan drainResult {
	ch := make(chan drainResult, 1)
	go func() {
		// No t.Fatal off the test's goroutine: a failed request is a
		// result with code 0 and the error as its text.
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, srvURL+path, rd)
		if err != nil {
			ch <- drainResult{method, body, 0, err.Error()}
			return
		}
		req.Host = "shop.example.com"
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			ch <- drainResult{method, body, 0, err.Error()}
			return
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		ch <- drainResult{method, body, resp.StatusCode, string(b)}
	}()
	return ch
}

// parkOn sends method until one lands where landed reports it did (the
// hub picks copies in turn, and the other copy answers at once), and
// returns that request's channel.
func parkOn(t *testing.T, srvURL, method, path, body string, landed func() bool) <-chan drainResult {
	t.Helper()
	for range 20 {
		ch := drainAsync(t, srvURL, method, path, body)
		deadline := time.After(5 * time.Second)
		for {
			if landed() {
				return ch
			}
			select {
			case r := <-ch:
				if r.code != 200 || !strings.HasPrefix(r.got, "box-01 ") {
					t.Fatalf("%s %s on the other copy: %d %q", method, path, r.code, r.got)
				}
			case <-deadline:
				t.Fatalf("%s %s never landed", method, path)
			case <-time.After(5 * time.Millisecond):
				continue
			}
			break
		}
	}
	t.Fatalf("%s %s never landed in 20 tries", method, path)
	return nil
}

// TestReplicaRequestsCrossingDrainServedBySurvivor is R26's witness through
// the real hub and box wiring: box-00 begins its shutdown, and the hub,
// which has not yet read box-00's GOAWAY (held back at the hub), keeps
// sending it new streams, POSTs with bodies among them. box-00's server
// drops every one unprocessed (above the GOAWAY's last stream); once the
// hub reads the GOAWAY it knows they were never processed, and serves
// them all from box-01: zero failures, none reaching box-00's edge. A
// request box-00 accepted before the drain keeps the connection open and
// finishes there.
func TestReplicaRequestsCrossingDrainServedBySurvivor(t *testing.T) {
	r := newReplicaDrainRig(t, drainRigOpts{drains: true, holdGoAway: true})
	b0, b1 := r.boxes[0], r.boxes[1]
	accepted := parkOn(t, r.url, "POST", "/slow?id=finish", "f", func() bool { return len(b0.inflight) > 0 })
	<-b0.inflight

	b0.edge.beginShutdown()
	replicaAwait(t, "box-00's GOAWAY to be held at the hub", func() bool { return r.hold.held.Load() >= 1 })
	if r.hub.channel("pi/box-00").cc.State().Closing {
		t.Fatal("the hub read the GOAWAY it was meant not to see yet")
	}
	reachedBefore, b1Before := b0.reached.Load(), b1.backend.Load()
	var crossing []<-chan drainResult
	for i := 0; i < 12; i++ {
		method, body := "POST", strings.Repeat("p", 1000+i)
		if i%2 == 1 {
			method, body = "GET", ""
		}
		crossing = append(crossing, drainAsync(t, r.url, method, "/", body))
	}
	// box-01's share answers at once; box-00's waits on a box that dropped
	// it, until the hub reads the GOAWAY.
	replicaAwait(t, "box-01's share of the requests", func() bool { return b1.backend.Load()-b1Before >= 6 })
	time.Sleep(100 * time.Millisecond)
	waiting := 12 - int(b1.backend.Load()-b1Before)
	r.hold.releaseGoAway()
	for _, ch := range crossing {
		res := <-ch
		// TestReplicaRequestsCrossingDrainServedBySurvivor
		if res.code != 200 || res.got != "box-01 "+res.method+" "+res.body {
			t.Errorf("a request crossing the drain: %s %d %q, want box-01's answer", res.method, res.code, res.got)
		}
	}
	if waiting == 0 || b0.reached.Load() != reachedBefore || b1.backend.Load()-b1Before != 12 {
		t.Fatalf("crossing: %d waited on box-00, %d reached box-00's edge, box-01 served %d of 12", waiting, b0.reached.Load()-reachedBefore, b1.backend.Load()-b1Before)
	}
	b0.releaseFinish()
	if res := <-accepted; res.code != 200 || res.got != "box-00 POST f" {
		t.Fatalf("the request accepted before the drain: %d %q", res.code, res.got)
	}
}

// TestReplicaGapRequestsServedBySurvivor is R27's witness through the real
// hub and box wiring, in drill 3's order: systemd stops box-00's app (a
// stop the activator did not ask for), requests arrive in the gap, then
// box-00's edge begins its shutdown. Every gap request, GETs and POSTs, is
// served by box-01 with zero failures:
//   - one whose wake fails at once in the gap is refused (the app stopped
//     outside the activator) before the edge's shutdown;
//   - ones waiting on the wake are refused when the shutdown begins.
//
// None reached box-00's app; box-00 answered none.
func TestReplicaGapRequestsServedBySurvivor(t *testing.T) {
	act := newReplicaGapActivator()
	act.failFast.Store(1)
	r := newReplicaDrainRig(t, drainRigOpts{drains: true, act: act})
	b0 := r.boxes[0]
	served := map[string]int{}
	for i := 0; i < 4; i++ {
		code, body := drainDo(t, r.url, "GET", "/", "")
		if code != 200 {
			t.Fatalf("before the stop: %d %q", code, body)
		}
		served[strings.Fields(body)[0]]++
	}
	if served["box-00"] == 0 || served["box-01"] == 0 {
		t.Fatalf("both copies did not serve: %v", served)
	}
	appBefore := b0.backend.Load()

	act.stopApp()
	// A gap request whose wake fails at once.
	fast := parkOn(t, r.url, "POST", "/", "fast", func() bool { return act.refused.Load() >= 1 })
	// The refusal took box-00 out of the live set and the hub retried the
	// POST on box-01. Its answer shows the hub has processed the refusal,
	// so relive below brings box-00 back rather than finding both copies
	// still live (#1833). box-00 is still up, so it comes back, and the
	// next gap requests wait on its wake.
	if res := <-fast; res.code != 200 || res.got != "box-01 "+res.method+" "+res.body {
		t.Errorf("the fast gap request: %s %d %q, want box-01's answer", res.method, res.code, res.got)
	}
	r.relive(t)
	var gap []<-chan drainResult
	gap = append(gap, parkOn(t, r.url, "POST", "/", "waits", func() bool { return act.parked.Load() >= 1 }))
	gap = append(gap, parkOn(t, r.url, "GET", "/", "", func() bool { return act.parked.Load() >= 2 }))

	b0.edge.beginShutdown()
	for _, ch := range gap {
		res := <-ch
		// TestReplicaGapRequestsServedBySurvivor
		if res.code != 200 || res.got != "box-01 "+res.method+" "+res.body {
			t.Errorf("a gap request: %s %d %q, want box-01's answer", res.method, res.code, res.got)
		}
	}
	if act.refused.Load() != 3 || act.answered.Load() != 0 || b0.backend.Load() != appBefore {
		t.Fatalf("box-00 refused %d, answered %d, its app saw %d gap requests; want 3, 0, 0", act.refused.Load(), act.answered.Load(), b0.backend.Load()-appBefore)
	}
}

// replicaGenActivator stands in for a box's activator while it still
// proxies (#511 R27, review round 2): it passes every request to the
// edge's proxy, which for an instance with generations on is the real
// appSocketProxy, genRoundTripper and dial hold, over the fake generation
// source it embeds; and it answers StoppedOutside as the test says.
type replicaGenActivator struct {
	*fakeGens
	trace      *httptrace.ClientTrace // optional app connection checkout hook
	app        *genApp
	sock       string
	handler    http.Handler
	singleCopy bool // box-00's row is a single-copy row, not a two-copy set
	outside    atomic.Bool
	// gate, when set, holds each request between the activator taking it
	// (the route already selected) and its proxy (the dial), until closed
	// (R28 review round 1); gated counts the requests it holds.
	gate  atomic.Pointer[chan struct{}]
	gated atomic.Int32
}

// restartApp is the activator starting the app again on its socket.
func (a *replicaGenActivator) restartApp(t *testing.T) {
	t.Helper()
	a.app = startGenApp(t, a.sock, a.handler)
}

func newReplicaGenActivator() *replicaGenActivator {
	return &replicaGenActivator{fakeGens: newFakeGens(true)}
}

func (a *replicaGenActivator) ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) bool {
	if g := a.gate.Load(); g != nil {
		a.gated.Add(1)
		select {
		case <-*g:
		case <-r.Context().Done():
			return true
		}
	}
	if a.trace != nil {
		trace := *a.trace
		r = r.WithContext(httptrace.WithClientTrace(r.Context(), &trace))
	}
	proxy.ServeHTTP(w, r)
	return true
}
func (a *replicaGenActivator) RetireExcept(map[string]bool) {}
func (a *replicaGenActivator) AdmitHeldLeg(context.Context, registry.Route) (HeldLeg, error) {
	return nil, io.EOF
}
func (a *replicaGenActivator) HeldAdmissible(string) bool   { return false }
func (a *replicaGenActivator) SetHeldWakeHook(func(string)) {}
func (a *replicaGenActivator) StoppedOutside(string) bool   { return a.outside.Load() }

// TestReplicaDialHoldEndsAndRefuses is R27's app-proxy witness (review
// round 2) through the real genRoundTripper and dial path on box-00:
// systemd stops box-00's app, while the activator still has its
// generation current, so a gap POST and a gap GET wait in dialGenUntil's
// 13 s hold. The hold ends at once when the box's drain closes (or, in the
// second case, as soon as the app is known stopped from outside), the
// requests are refused with REFUSED_STREAM (refuseUnreachedApp: no app
// byte written), and the hub serves both from box-01: zero failures, well
// inside the hold.
func TestReplicaDialHoldEndsAndRefuses(t *testing.T) {
	for _, trigger := range []string{"drain", "stopped outside"} {
		t.Run(trigger, func(t *testing.T) {
			genAct := newReplicaGenActivator()
			r := newReplicaDrainRig(t, drainRigOpts{drains: true, genAct: genAct})
			b0 := r.boxes[0]
			served := map[string]int{}
			for i := 0; i < 4; i++ {
				code, body := drainDo(t, r.url, "GET", "/", "")
				if code != 200 {
					t.Fatalf("before the stop: %d %q", code, body)
				}
				served[strings.Fields(body)[0]]++
			}
			if served["box-00"] == 0 || served["box-01"] == 0 {
				t.Fatalf("both copies did not serve: %v", served)
			}
			appBefore := b0.backend.Load()
			genAct.app.stop()
			base := b0.reached.Load()
			gap := []<-chan drainResult{
				parkOn(t, r.url, "POST", "/", "order", func() bool { return b0.reached.Load() >= base+1 }),
				parkOn(t, r.url, "GET", "/", "", func() bool { return b0.reached.Load() >= base+2 }),
			}
			// Both are in box-00's dial hold now.
			time.Sleep(300 * time.Millisecond)
			start := time.Now()
			switch trigger {
			case "drain":
				b0.edge.beginShutdown()
			case "stopped outside":
				genAct.outside.Store(true)
			}
			for _, ch := range gap {
				res := <-ch
				// TestReplicaDialHoldEndsAndRefuses
				if res.code != 200 || res.got != "box-01 "+res.method+" "+res.body {
					t.Errorf("%s: a gap request: %s %d %q, want box-01's answer", trigger, res.method, res.code, res.got)
				}
			}
			if took := time.Since(start); took > 2*time.Second {
				t.Fatalf("%s: the hold ended %s after the trigger, want at once (the hold is %s)", trigger, took, localDialHold)
			}
			if b0.backend.Load() != appBefore {
				t.Fatal("box-00's app saw a gap request")
			}
		})
	}
}

// TestReplicaDialWrittenIsNotRefused is the negative: once the request was
// written to the app (here the app reads it and drops the connection
// without an answer), box-00 answers its 502 and nothing is refused or
// repeated, even with its app stopped from outside.
func TestReplicaDialWrittenIsNotRefused(t *testing.T) {
	genAct := newReplicaGenActivator()
	r := newReplicaDrainRig(t, drainRigOpts{drains: true, genAct: genAct})
	b0, b1 := r.boxes[0], r.boxes[1]
	genAct.outside.Store(true)
	for i := 0; i < 10; i++ {
		b1Before := b1.backend.Load()
		code, got := drainDo(t, r.url, "POST", "/written", "x")
		if strings.HasPrefix(got, "box-01 ") {
			continue
		}
		// TestReplicaDialWrittenIsNotRefused
		if code != http.StatusBadGateway || b1.backend.Load() != b1Before || b0.backend.Load() == 0 {
			t.Fatalf("a POST written to box-00's app: %d %q, box-01 saw %d, box-00's app saw %d", code, got, b1.backend.Load()-b1Before, b0.backend.Load())
		}
		return
	}
	t.Fatal("no POST reached box-00")
}

// TestSingleCopyDialHoldWaitsForRestart (#511 R27, review round 3): on a
// single-copy row an outside stop does not end the dial hold or refuse
// the request: no other copy could serve it. box-00's app is stopped from
// outside, a POST waits in the real dial hold, the app is started again
// inside the hold, and box-00 serves the POST: no refusal, no 503.
func TestSingleCopyDialHoldWaitsForRestart(t *testing.T) {
	genAct := newReplicaGenActivator()
	genAct.singleCopy = true
	r := newReplicaDrainRig(t, drainRigOpts{drains: true, genAct: genAct})
	b0 := r.boxes[0]
	genAct.app.stop()
	genAct.outside.Store(true)
	base := b0.reached.Load()
	held := parkOn(t, r.url, "POST", "/", "kept", func() bool { return b0.reached.Load() >= base+1 })
	time.Sleep(500 * time.Millisecond)
	select {
	case res := <-held:
		t.Fatalf("an outside stop ended a single-copy row's hold: %d %q", res.code, res.got)
	default:
	}
	genAct.restartApp(t)
	res := <-held
	// TestSingleCopyDialHoldWaitsForRestart
	if res.code != 200 || res.got != "box-00 POST kept" {
		t.Fatalf("a single-copy row's request across the app's restart: %d %q, want box-00's answer", res.code, res.got)
	}
}
