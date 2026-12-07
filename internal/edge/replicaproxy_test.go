package edge

import (
	"context"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/tunnelclient"
	"golang.org/x/net/http2"
)

// Real h2 ClientConns keep the dispatch boundary in the fixture.
func replicaProxyFixture(t *testing.T, handlers ...http.HandlerFunc) (*TunnelHub, *replicaProber, registry.Route) {
	t.Helper()
	return replicaProxyFixtureWrap(t, nil, handlers...)
}

// replicaProxyFixtureWrap lets a test stand in box i's tunnel, on the hub's
// end (hubSide) or the box's.
func replicaProxyFixtureWrap(t *testing.T, wrap func(i int, hubSide bool, c net.Conn) net.Conn, handlers ...http.HandlerFunc) (*TunnelHub, *replicaProber, registry.Route) {
	t.Helper()
	hub, rt := replicaHubFixture(t, len(handlers))
	clock := newReplicaTestClock()
	p := newReplicaProber(hub, nil, clock)
	p.routes[rt.Host] = rt
	for i, handler := range handlers {
		box := fmt.Sprintf("box-%02d", i)
		channel := "pi/" + box
		hub.CloseChannel(channel)
		a, b := net.Pipe()
		var served net.Conn = b
		if wrap != nil {
			served = wrap(i, false, b)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			tunnelclient.ServeWith(served, tunnelclient.Mark(handler), tunnelclient.DefaultLimits)
		}()
		var hubEnd net.Conn = a
		if wrap != nil {
			hubEnd = wrap(i, true, a)
		}
		wire := &tunnelWire{Conn: hubEnd, closed: make(chan struct{})}
		//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
		cc, err := (&http2.Transport{}).NewClientConn(wire)
		if err != nil {
			t.Fatal(err)
		}
		hub.mu.Lock()
		hub.nextGeneration++
		tc := &tunnelConn{raw: wire, cc: cc, closed: wire.closed, generation: hub.nextGeneration, caps: tunnelclient.CapUpgrade}
		hub.conns[channel] = tc
		hub.mu.Unlock()
		c := replicaTestCopy(rt, box)
		c.ObservedAt = clock.Now()
		p.jobs[replicaSlot{rt.Host, box}] = &replicaJob{key: replicaJobKey{rt.Host, rt.ReplicaIncarnation, box}, route: rt, channel: channel, conn: tc, sample: c}
		t.Cleanup(func() {
			cc.Close()
			served.Close()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("h2 fixture did not stop")
			}
		})
	}
	return hub, p, rt
}

func replicaDispatchRequest(t *testing.T, method string, body io.Reader) *http.Request {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	r, err := http.NewRequestWithContext(ctx, method, "https://shop.example.com/", body)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestReplicaRoundRobinAndEjection(t *testing.T) {
	var counts [2]atomic.Int32
	hub, p, rt := replicaProxyFixture(t,
		func(w http.ResponseWriter, r *http.Request) { counts[0].Add(1); io.WriteString(w, "A") },
		func(w http.ResponseWriter, r *http.Request) { counts[1].Add(1); io.WriteString(w, "B") })
	proxy := replicaProxy(rt.Host, "pi", p, hub)
	srv := httptest.NewServer(proxy)
	defer srv.Close()
	client := srv.Client()
	client.Timeout = 10 * time.Second
	for i := 0; i < 1000; i++ {
		resp, err := client.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	if d := counts[0].Load() - counts[1].Load(); d < -1 || d > 1 {
		t.Fatalf("unbalanced: %v %v", counts[0].Load(), counts[1].Load())
	}
	transport := proxy.Transport.(*replicaTransport)
	transport.cursor.Store(math.MaxUint64)
	for i := 0; i < 4; i++ {
		resp, err := client.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	p.Eject(rt.Host, "box-00")
	for i := 0; i < 3; i++ {
		resp, err := client.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) != "B" {
			t.Fatalf("after eject: %s", b)
		}
	}
}

func TestReplicaNoHealthyCopies(t *testing.T) {
	hub, p, rt := replicaProxyFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("unhealthy copy dispatched") })
	p.Eject(rt.Host, "box-00")
	w := httptest.NewRecorder()
	replicaProxy(rt.Host, "pi", p, hub).ServeHTTP(w, replicaDispatchRequest(t, "GET", nil))
	if w.Code != 503 || w.Header().Get("Retry-After") != "2" || w.Body.String() != "no healthy copy is available. try again shortly\n" {
		t.Fatalf("%d %v %q", w.Code, w.Header(), w.Body.String())
	}
}

func TestReplicaSamplesAgeOut(t *testing.T) {
	hub, p, rt := replicaProxyFixture(t, func(http.ResponseWriter, *http.Request) {})
	_ = hub
	clock := p.clock.(*replicaTestClock)
	// Revision skew preserves the accepted sample, not indefinite selection.
	r := p.routes[rt.Host]
	r.ReplicaRevision++
	p.routes[rt.Host] = r
	clock.advance(3 * time.Second)
	if len(p.Live(rt.Host)) != 1 {
		t.Fatal("fresh boundary sample lost or revision filtered")
	}
	clock.advance(time.Nanosecond)
	if len(p.Live(rt.Host)) != 0 {
		t.Fatal("stale sample selectable")
	}
}

func TestReplicaStreamingAndUpgradeLoss(t *testing.T) {
	t.Run("stream", func(t *testing.T) {
		var attempts atomic.Int32
		hub, p, rt := replicaProxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			io.WriteString(w, "first\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}, func(w http.ResponseWriter, r *http.Request) { attempts.Add(1); io.WriteString(w, "B") })
		proxy := replicaProxy(rt.Host, "pi", p, hub)
		srv := httptest.NewServer(proxy)
		defer srv.Close()
		client := srv.Client()
		client.Timeout = 10 * time.Second
		resp, err := client.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 6)
		if _, err := io.ReadFull(resp.Body, b); err != nil {
			t.Fatal(err)
		}
		hub.CloseChannel("pi/box-00")
		_, err = io.ReadAll(resp.Body)
		resp.Body.Close()
		if err == nil || attempts.Load() != 1 {
			t.Fatalf("stream replay: %v %d", err, attempts.Load())
		}
		resp, err = client.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		b, err = io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(b) != "B" {
			t.Fatalf("reconnect: %q %v", b, err)
		}
	})
	t.Run("500", func(t *testing.T) {
		var calls atomic.Int32
		h, p, rt := replicaProxyFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(500) }, func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
		resp, err := replicaProxy(rt.Host, "pi", p, h).Transport.RoundTrip(replicaDispatchRequest(t, "GET", nil))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 500 || calls.Load() != 1 {
			t.Fatal("HTTP failure retried")
		}
	})
}

func replicaUpgradeAdmission(h *TunnelHub, rt registry.Route) upgradeAdmission {
	ten := tenancy{Arm: ArmForward, Account: rt.Account, App: rt.App, Fleet: "pi"}
	e := &Edge{}
	ups := map[string]upstream{rt.Host: {route: rt, tenancy: ten}}
	e.storeHosts(ups)
	h.edge = e
	return upgradeAdmission{Host: rt.Host, Path: "/socket", Tenancy: ten}
}

func TestReplicaStreamingAndUpgradeLossUpgrade(t *testing.T) {
	var calls atomic.Int32
	f := func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		io.WriteString(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		rw.Flush()
		io.Copy(conn, conn)
	}
	h, p, rt := replicaProxyFixture(t, f, f)
	adm := replicaUpgradeAdmission(h, rt)
	proxy := replicaProxy(rt.Host, "pi", p, h)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(w, r.WithContext(withUpgradeAdmission(r.Context(), adm)))
	}))
	defer srv.Close()
	c, br, resp, _, err := rawUpgrade(srv.URL, rt.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if resp.StatusCode != 101 {
		t.Fatalf("upgrade status %d", resp.StatusCode)
	}
	// The header deadline must not become an upgraded stream lifetime.
	time.Sleep(replicaAttemptTimeout + 20*time.Millisecond)
	io.WriteString(c, "ping\n")
	if line, err := br.ReadString('\n'); err != nil || line != "ping\n" {
		t.Fatalf("upgrade expired: %q %v", line, err)
	}
	old := h.channel("pi/box-00")
	h.CloseChannel("pi/box-00")
	if _, err := br.ReadByte(); err == nil || calls.Load() != 1 {
		t.Fatal("101 was replayed")
	}
	waitOpen(t, h.edge, old, 0, "lost upgrade")
	c2, _, resp, _, err := rawUpgrade(srv.URL, rt.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if resp.StatusCode != 101 || calls.Load() != 2 {
		t.Fatal("upgrade reconnect did not select survivor")
	}
	c2.Close()
	waitOpen(t, h.edge, h.channel("pi/box-01"), 0, "client closed")
}

func TestReplicaUpgradeReservationCleanup(t *testing.T) {
	h, _, rt := replicaProxyFixture(t, func(w http.ResponseWriter, r *http.Request) { panic(http.ErrAbortHandler) })
	adm := replicaUpgradeAdmission(h, rt)
	req := replicaDispatchRequest(t, "GET", nil)
	req = req.WithContext(withUpgradeAdmission(req.Context(), adm))
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	_, reach, err := h.replicaRoundTrip("pi/box-00", req)
	dispatched := reach == reachMaybe
	// The parent context is still live: only transport cleanup can release.
	if err == nil || !dispatched || heldFor(h.edge, rt.Host) != 0 {
		t.Fatal("failed upgrade retained its reservation")
	}
}

func TestReplicaUpgradeAdmissionEveryAttempt(t *testing.T) {
	for _, mode := range []string{"capability", "cap", "tenancy", "no admission"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			h, p, rt := replicaProxyFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); panic(http.ErrAbortHandler) }, func(w http.ResponseWriter, r *http.Request) { t.Error("refused upgrade reached second copy") })
			adm := replicaUpgradeAdmission(h, rt)
			tc := h.channel("pi/box-01")
			switch mode {
			case "capability":
				tc.caps = ""
			case "cap":
				h.edge.open.perConn = map[*tunnelConn]int{tc: h.upgradeCap}
			case "tenancy":
				adm.Tenancy.App = "another"
			}
			req := replicaDispatchRequest(t, "GET", nil)
			if mode != "no admission" {
				req = req.WithContext(withUpgradeAdmission(req.Context(), adm))
			}
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
			_, err := replicaProxy(rt.Host, "pi", p, h).Transport.RoundTrip(req)
			if err == nil || heldFor(h.edge, rt.Host) != 0 {
				t.Fatal("admission bypass or leaked reservation")
			}
			want := int32(1)
			if mode == "tenancy" || mode == "no admission" {
				want = 0
			}
			if calls.Load() != want {
				t.Fatalf("first copy calls %d want %d", calls.Load(), want)
			}
		})
	}
}

func TestReplicaClientResponseMeteredOnce(t *testing.T) {
	h, p, rt := replicaProxyFixture(t, func(w http.ResponseWriter, r *http.Request) { panic(http.ErrAbortHandler) }, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "served") })
	e := edgeWithBackend(t, http.NotFoundHandler())
	// Fixture-only installation; Reload and FleetArmVerdict belong to Task 3.
	ups := map[string]upstream{rt.Host: {route: rt, proxy: replicaProxy(rt.Host, "pi", p, h), viaTunnel: true}}
	e.storeHosts(ups)
	meter := NewUsageMeter()
	e.EnableUsage(meter)
	records := &memRecorder{}
	e.EnableRequestRecords(records)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest("GET", "http://"+rt.Host+"/", nil))
	row := meter.Drain().Rows[rt.Host]
	if w.Code != 200 || w.Body.String() != "served" || row.Requests != 1 || row.BytesOut != 6 {
		t.Fatalf("response/meter: %d %q %+v", w.Code, w.Body.String(), row)
	}
	if len(records.resp) != 1 || records.resp[0].Attempts != 2 || records.resp[0].SelectedBox != "box-01" {
		t.Fatalf("records: %+v", records.resp)
	}
}
