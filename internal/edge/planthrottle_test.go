package edge

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/registry"
)

const (
	ptHost      = "throttled.example"
	ptOtherHost = "other.example"
)

// throttleScene: two instances of two accounts behind one edge, the plan
// throttle hook answering from on/awake for bdk, and a frozen clock for
// the throttle's bucket so the rule is exact.
func throttleScene(t *testing.T, on, awake *atomic.Bool, backend string) *rateScene {
	t.Helper()
	s := newRateScene(t, "", nil,
		registry.Route{Host: ptHost, Kind: "instance", Addr: backend, Status: "ready", App: "web", Account: "bdk"},
		registry.Route{Host: ptOtherHost, Kind: "instance", Addr: backend, Status: "ready", App: "shop", Account: "bdm"},
	)
	frozen := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	s.e.planLimiter = ratelimit.NewLimiter(func() time.Time { return frozen }, 1000)
	s.e.SetPlanGovernedFor(func(rt registry.Route) bool { return rt.Account == "bdk" })
	s.e.SetPlanThrottleFor(func(rt registry.Route) (plans.Throttle, bool) {
		if rt.Account != "bdk" || !on.Load() {
			return plans.Throttle{}, false
		}
		return plans.Throttle{Bandwidth: true, Awake: awake.Load(), Until: frozen.Add(time.Hour)}, true
	})
	return s
}

func okBackend(t *testing.T) string {
	t.Helper()
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	t.Cleanup(b.Close)
	return b.Listener.Addr().String()
}

func TestThrottleRefusesPastTheRule(t *testing.T) {
	var on, awake atomic.Bool
	on.Store(true)
	s := throttleScene(t, &on, &awake, okBackend(t))
	for i := 0; i < plans.ThrottleRule.Burst; i++ {
		wantOK(t, s.get(t, "203.0.113.1", ptHost, "/"), fmt.Sprintf("request %d within the burst", i))
	}
	res := s.get(t, "203.0.113.9", ptHost, "/") // another client: the bucket is the account's
	if res.status != http.StatusTooManyRequests || res.header.Get("Retry-After") == "" || res.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("past the throttle: %d %v, want a 429 with Retry-After and no-store (even in observe mode)", res.status, res.header)
	}
}

func TestThrottleIsPerAccount(t *testing.T) {
	var on, awake atomic.Bool
	on.Store(true)
	s := throttleScene(t, &on, &awake, okBackend(t))
	for i := 0; i <= plans.ThrottleRule.Burst; i++ {
		s.get(t, "203.0.113.1", ptHost, "/")
	}
	for i := 0; i < 40; i++ {
		wantOK(t, s.get(t, "203.0.113.1", ptOtherHost, "/"), "another account's instance")
	}
}

func TestNoThrottleHookUnchanged(t *testing.T) {
	s := newRateScene(t, "", nil, registry.Route{Host: ptHost, Kind: "instance", Addr: okBackend(t), Status: "ready", App: "web", Account: "bdk"})
	for i := 0; i < 60; i++ {
		wantOK(t, s.get(t, "203.0.113.1", ptHost, "/"), "no hook")
	}
}

// openSocket upgrades a raw connection to host and returns its reader.
func openSocket(t *testing.T, s *rateScene, host string) (net.Conn, *bufio.Reader, int) {
	t.Helper()
	c, err := net.Dial("tcp", s.front.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "GET /socket HTTP/1.1\r\nHost: %s\r\n%s: 203.0.113.1\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", host, rlPeerHeader)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}
	return c, br, resp.StatusCode
}

func TestAwakeThrottleClosesAndRefusesUpgrades(t *testing.T) {
	ws := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/socket" {
			io.WriteString(w, "ok")
			return
		}
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		buf.Flush()
		for {
			line, err := buf.ReadString('\n')
			if err != nil {
				return
			}
			buf.WriteString("echo:" + line)
			buf.Flush()
		}
	}))
	t.Cleanup(ws.Close)
	var on, awake atomic.Bool
	s := throttleScene(t, &on, &awake, ws.Listener.Addr().String())

	c, br, status := openSocket(t, s, ptHost)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("handshake before the throttle = %d", status)
	}
	fmt.Fprint(c, "one\n")
	if line, err := br.ReadString('\n'); err != nil || line != "echo:one\n" {
		t.Fatalf("echo = %q, %v", line, err)
	}

	on.Store(true)
	awake.Store(true)
	if n := s.e.CloseAccountUpgrades("bdk"); n != 1 {
		t.Fatalf("CloseAccountUpgrades = %d, want 1", n)
	}
	// The close is asynchronous: the proxy's copy loops end when the
	// cancelled context reaches them, so a line written at once can still be
	// echoed. Wait (bounded) for the socket to close rather than race it.
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.SetDeadline(time.Now().Add(time.Second))
		fmt.Fprint(c, "two\n")
		if _, err := br.ReadString('\n'); err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Fatal("the socket neither echoed nor closed after the account was awake-throttled")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the socket stayed open after the account was awake-throttled")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, _, status := openSocket(t, s, ptHost); status != http.StatusTooManyRequests {
		t.Fatalf("new upgrade while awake-throttled = %d, want 429", status)
	}
	wantOK(t, s.get(t, "203.0.113.1", ptHost, "/plain"), "a plain request while awake-throttled")
}

// Astra plans-4c finding 1: a cache hit spends the throttled account's
// bucket too; the #358 limit still never limits a hit.
func TestThrottleAppliesToCacheHits(t *testing.T) {
	ts, _ := countingUpstream(t, "cached page", map[string]string{"Cache-Control": "public, max-age=60"})
	var on, awake atomic.Bool
	on.Store(true)
	s := throttleScene(t, &on, &awake, ts.Listener.Addr().String())
	s.e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
	for i := 0; i < plans.ThrottleRule.Burst; i++ {
		wantOK(t, s.get(t, "203.0.113.1", ptHost, "/page"), fmt.Sprintf("request %d within the burst", i))
	}
	if res := s.get(t, "203.0.113.1", ptHost, "/page"); res.status != http.StatusTooManyRequests {
		t.Fatalf("a cache hit past the throttle: %d, want 429", res.status)
	}
}

// Finding 2: an upgrade is registered before the throttle is asked, so a
// close that lands between the two still reaches it.
func TestUpgradeRegisteredBeforeTheThrottleCheck(t *testing.T) {
	ws := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		buf.Flush()
		for {
			line, err := buf.ReadString('\n')
			if err != nil {
				return
			}
			buf.WriteString("echo:" + line)
			buf.Flush()
		}
	}))
	t.Cleanup(ws.Close)
	s := newRateScene(t, "", nil, registry.Route{Host: ptHost, Kind: "instance", Addr: ws.Listener.Addr().String(), Status: "ready", App: "web", Account: "bdk"})
	s.e.SetPlanGovernedFor(func(registry.Route) bool { return true })
	var once atomic.Bool
	s.e.SetPlanThrottleFor(func(rt registry.Route) (plans.Throttle, bool) {
		if once.CompareAndSwap(false, true) {
			// The host publishes an awake throttle and closes the account's
			// upgrades while this request is between registration and the
			// throttle check; this check still saw the old snapshot.
			s.e.CloseAccountUpgrades("bdk")
		}
		return plans.Throttle{}, false
	})
	c, br, status := openSocket(t, s, ptHost)
	if status == http.StatusSwitchingProtocols {
		fmt.Fprint(c, "one\n")
		if line, err := br.ReadString('\n'); err == nil {
			t.Fatalf("the upgrade escaped the close: echoed %q", line)
		}
	}
}

// Finding 4: with plans off for the account nothing is tracked.
func TestUpgradesUntrackedWhenNotGoverned(t *testing.T) {
	ws := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		buf.Flush()
		io.Copy(io.Discard, buf)
	}))
	t.Cleanup(ws.Close)
	s := newRateScene(t, "", nil, registry.Route{Host: ptHost, Kind: "instance", Addr: ws.Listener.Addr().String(), Status: "ready", App: "web", Account: "bdk"})
	s.e.SetPlanThrottleFor(func(registry.Route) (plans.Throttle, bool) { return plans.Throttle{}, false })
	s.e.SetPlanGovernedFor(func(registry.Route) bool { return false })
	if _, _, status := openSocket(t, s, ptHost); status != http.StatusSwitchingProtocols {
		t.Fatalf("handshake = %d", status)
	}
	s.e.upgradesMu.Lock()
	n := len(s.e.upgrades)
	s.e.upgradesMu.Unlock()
	if n != 0 {
		t.Fatalf("%d account(s) tracked with plans off", n)
	}
}

// Finding 5: a plan-throttle refusal is counted as its own reason.
func TestPlanThrottleRefusalCounted(t *testing.T) {
	var on, awake atomic.Bool
	on.Store(true)
	s := throttleScene(t, &on, &awake, okBackend(t))
	m := NewUsageMeter()
	s.e.EnableUsage(m)
	for i := 0; i <= plans.ThrottleRule.Burst; i++ {
		s.get(t, "203.0.113.1", ptHost, "/")
	}
	row := m.Drain().Rows[ptHost]
	if row.PlanThrottled != 1 || row.RateShed != 0 || row.RateCeiling != 0 {
		t.Fatalf("row = %+v, want one plan-throttle refusal and no #358 counts", row)
	}
}
