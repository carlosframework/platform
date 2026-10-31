package edge

// Fleet public routes, Task 5 (spec §4.8, §8 test 7): a forward row's rate
// limit, plan throttle and upgrade tracking apply once, at the hub, and the
// fleet edge keeps exempting what arrives over the tunnel.
//
// Both edges come from forwardHubAndBox. The box is a real Edge whose own
// row for the host carries a LOWER rate limit (burst 1) than the hub's
// forward row (burst 2), so a box that also enforced would refuse the second
// tunneled request: only the hub enforces (preflight T5). Both limiters run
// on a frozen clock, so the buckets never refill during a test.
// CARLOS_RATE_LIMIT is set before forwardHubAndBox, because New reads it once.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/registry"
)

const (
	polHost    = "shop.example.com"
	polHubRate = `{"rate":1,"burst":2}` // the hub's forward row: two requests, then 429
	polBoxRate = `{"rate":1,"burst":1}` // the box's own row: one, if it ever judged
)

// polBackend is the app behind the fleet edge. It counts what reaches it,
// answers a GET with "ok", and answers an upgrade with a 101 and then echoes
// lines on the hijacked connection until the client or the hub goes away.
type polBackend struct {
	mu       sync.Mutex
	gets     int
	upgrades int
	closed   chan struct{} // one send per upgraded connection that ends
}

func (b *polBackend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !isUpgradeRequest(r) {
		b.mu.Lock()
		b.gets++
		b.mu.Unlock()
		io.WriteString(w, "ok")
		return
	}
	b.mu.Lock()
	b.upgrades++
	b.mu.Unlock()
	conn, buf, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	defer func() {
		conn.Close()
		b.closed <- struct{}{}
	}()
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
}

func (b *polBackend) counts() (gets, upgrades int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.gets, b.upgrades
}

// policyScene is forwardHubAndBox in enforce mode: the hub's forward row for
// polHost carries polHubRate, the box's own row polBoxRate, and both edges'
// limiters are on a frozen clock.
func policyScene(t *testing.T) (hubURL string, hub, box *Edge, app *polBackend) {
	t.Helper()
	return policySceneRates(t, polHubRate, polBoxRate)
}

// policySceneRates is policyScene with the two rows' rate limits given, so a
// plan-throttle test can keep the per-instance limit out of its way. Both
// edges' plan limiters are on the same frozen clock as their rate limiters.
func policySceneRates(t *testing.T, hubRate, boxRate string) (hubURL string, hub, box *Edge, app *polBackend) {
	t.Helper()
	t.Setenv("CARLOS_RATE_LIMIT", "enforce")
	app = &polBackend{closed: make(chan struct{}, 8)}
	appAddr := startPolBackend(t, app)
	fwd := forwardRow(polHost, "home", fwdOwner)
	fwd.RateLimit = hubRate
	hubURL, hub, box = forwardHubAndBox(t, []registry.Route{fwd},
		[]registry.Route{{Host: polHost, Kind: "instance", Status: "ready", Addr: appAddr, Account: fwdOwner, App: "shop", RateLimit: boxRate}},
		nil)
	for name, e := range map[string]*Edge{"hub": hub, "box": box} {
		if e.rateMode != RateEnforce {
			t.Fatalf("the %s's rate mode is %v, want enforce", name, e.rateMode)
		}
	}
	for _, c := range []struct {
		name string
		e    *Edge
		col  string
	}{{"hub's forward row", hub, hubRate}, {"box's row", box, boxRate}} {
		want, err := ratelimit.Parse(c.col)
		if err != nil {
			t.Fatal(err)
		}
		if got := c.e.current()[polHost].rate; got.Burst != want.Burst {
			t.Fatalf("the %s parsed to %+v, want burst %d (the row's RateLimit)", c.name, got, want.Burst)
		}
	}
	frozen := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	for _, e := range []*Edge{hub, box} {
		e.rateLimiter = ratelimit.NewLimiter(func() time.Time { return frozen }, 1000)
		e.planLimiter = ratelimit.NewLimiter(func() time.Time { return frozen }, 1000)
	}
	return hubURL, hub, box, app
}

func startPolBackend(t *testing.T, h http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return ln.Addr().String()
}

// polUpgrade sends one WebSocket handshake for polHost to the hub on a raw
// connection and returns the connection, its reader and the answer.
func polUpgrade(t *testing.T, hubURL string) (net.Conn, *bufio.Reader, *http.Response, string) {
	t.Helper()
	c, err := net.Dial("tcp", strings.TrimPrefix(hubURL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "GET /socket HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", polHost)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}
	body := ""
	if resp.StatusCode != http.StatusSwitchingProtocols {
		b, _ := io.ReadAll(resp.Body)
		body = string(b)
	}
	return c, br, resp, body
}

// wantHubRefusal checks a refusal is the edge's 429, written at the hub.
func wantHubRefusal(t *testing.T, resp *http.Response, body, what string) {
	t.Helper()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("%s: status %d %q, want 429", what, resp.StatusCode, body)
	}
	if resp.Header.Get("Retry-After") == "" || resp.Header.Get("Cache-Control") != "no-store" || body != rateLimitBody {
		t.Fatalf("%s: %v %q, want the edge's whole refusal (Retry-After, no-store, its body)", what, resp.Header, body)
	}
}

func TestForwardRateLimitAtTheHubOnly(t *testing.T) {
	hubURL, _, _, app := policyScene(t)
	for i := 1; i <= 2; i++ {
		resp, body := fwdDo(t, hubURL, "GET", polHost, "/", "", nil)
		if resp.StatusCode != http.StatusOK || string(body) != "ok" {
			t.Fatalf("GET %d: %d %q, want the app's 200: within the hub's burst of 2, and the box, whose own row allows 1, must not judge a tunneled request", i, resp.StatusCode, body)
		}
	}
	resp, body := fwdDo(t, hubURL, "GET", polHost, "/", "", nil)
	wantHubRefusal(t, resp, string(body), "GET 3, past the forward row's burst")
	if gets, _ := app.counts(); gets != 2 {
		t.Fatalf("the app saw %d requests, want 2: the third is refused at the hub and never crosses the tunnel", gets)
	}
}

// An upgrade to a forward row crosses the fleet tunnel (#471): an admitted
// handshake gets the app's 101 through the hub and the box, and one past the
// hub's burst gets the edge's 429 and never reaches the box.
func TestForwardUpgradeIsLimitedAtTheHub(t *testing.T) {
	hubURL, _, _, app := policyScene(t)
	for i := 1; i <= 2; i++ {
		_, _, resp, body := polUpgrade(t, hubURL)
		if resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("handshake %d: %d %q, want the app's 101: admitted at the hub (its burst is 2) and carried by the tunnel", i, resp.StatusCode, body)
		}
	}
	_, _, resp, body := polUpgrade(t, hubURL)
	wantHubRefusal(t, resp, body, "handshake 3, past the forward row's burst")
	if got := resp.Header.Get("Retry-After"); got != "1" {
		t.Fatalf("handshake 3: Retry-After %q, want the rate limit's 1", got)
	}
	if _, ups := app.counts(); ups != 2 {
		t.Fatalf("the app saw %d upgrades, want 2", ups)
	}
}

// The plan throttle and upgrade tracking key on the forward row's account at
// the hub. "An open upgrade is closed" is shown twice: at the moment the hub
// asks the throttle about a handshake (trackUpgrade registers the request
// first, Astra plans-4c finding 2, so a CloseAccountUpgrades from inside the
// throttle hook finds it and cancels it: the window the host's pass relies
// on), and on a socket held open across the tunnel, whose close reaches the
// app behind the box (#471 spec §4.6).
func TestForwardPlanThrottleAndUpgradeClose(t *testing.T) {
	hubURL, hub, _, app := policyScene(t)
	var mu sync.Mutex
	throttled, closeInHook := true, false
	closedInHook := -1
	hub.SetPlanThrottleFor(func(rt registry.Route) (plans.Throttle, bool) {
		if rt.Account != fwdOwner {
			return plans.Throttle{}, false
		}
		mu.Lock()
		on, closeNow := throttled, closeInHook
		closeInHook = false
		mu.Unlock()
		if closeNow {
			n := hub.CloseAccountUpgrades(fwdOwner)
			mu.Lock()
			closedInHook = n
			mu.Unlock()
		}
		if !on {
			return plans.Throttle{}, false
		}
		return plans.Throttle{Bandwidth: true, Awake: true, Until: time.Now().Add(time.Hour)}, true
	})

	// Awake-throttled: the hub refuses the upgrade with the plan throttle's
	// 429 (Retry-After 60, not the rate limit's 1).
	_, _, resp, body := polUpgrade(t, hubURL)
	wantHubRefusal(t, resp, body, "a handshake while the account is awake-throttled")
	if got := resp.Header.Get("Retry-After"); got != "60" {
		t.Fatalf("Retry-After %q, want the plan throttle's 60", got)
	}
	if _, ups := app.counts(); ups != 0 {
		t.Fatalf("the app saw %d upgrades, want 0", ups)
	}

	// Plans govern bah and the throttle is lifted: the handshake is tracked
	// under bah while it is in flight, and closable.
	hub.SetPlanGovernedFor(func(rt registry.Route) bool { return rt.Account == fwdOwner })
	mu.Lock()
	throttled, closeInHook = false, true
	mu.Unlock()
	if _, _, resp, body := polUpgrade(t, hubURL); resp.StatusCode == http.StatusTooManyRequests {
		t.Fatalf("an unthrottled handshake: 429 %q", body)
	}
	mu.Lock()
	n := closedInHook
	mu.Unlock()
	if n != 1 {
		t.Fatalf("CloseAccountUpgrades(%q) during the forward row's handshake closed %d, want 1: the hub tracks a forward row's upgrade under its account", fwdOwner, n)
	}
	if n := hub.CloseAccountUpgrades(fwdOwner); n != 0 {
		t.Fatalf("CloseAccountUpgrades after the handshake ended closed %d, want 0", n)
	}

	// A socket held open across the tunnel: it echoes, then one
	// CloseAccountUpgrades at the hub closes it, and the app's end of it
	// closes within 2 s.
	c, br, resp, body := polUpgrade(t, hubURL)
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("the held socket's handshake: %d %q, want 101", resp.StatusCode, body)
	}
	io.WriteString(c, "ping\n")
	if line, err := br.ReadString('\n'); err != nil || line != "echo:ping\n" {
		t.Fatalf("the held socket: read %q, %v; want the app's echo", line, err)
	}
	if n := hub.CloseAccountUpgrades(fwdOwner); n != 1 {
		t.Fatalf("CloseAccountUpgrades(%q) with a socket open closed %d, want 1", fwdOwner, n)
	}
	// Every upgrade the app saw must close, the held socket among them. The
	// in-hook handshake above was cancelled before it reached the
	// transport; should its stream still have reached the app before its
	// reset, its close is counted too, rather than standing in for the
	// held socket's.
	deadline := time.After(2 * time.Second)
	for closes := 0; ; closes++ {
		if _, ups := app.counts(); closes >= ups {
			break
		}
		select {
		case <-app.closed:
		case <-deadline:
			t.Fatal("2 s after CloseAccountUpgrades the app's end of the socket is still open")
		}
	}
}

// polWideRate keeps the per-instance limit out of a plan-throttle test's
// way: a burst far above plans.ThrottleRule's, on both rows.
const polWideRate = `{"rate":1,"burst":500}`

// TestForwardPlanThrottlePlainHTTPAtTheHub (deferred minor, Task 5): a plain
// request to a forward row spends the account's plan-throttle bucket at the
// hub. The rule's burst is admitted and reaches the app; the next request is
// the hub's 429 and never crosses the tunnel.
func TestForwardPlanThrottlePlainHTTPAtTheHub(t *testing.T) {
	hubURL, hub, _, app := policySceneRates(t, polWideRate, polWideRate)
	hub.SetPlanThrottleFor(func(rt registry.Route) (plans.Throttle, bool) {
		if rt.Account != fwdOwner {
			return plans.Throttle{}, false
		}
		return plans.Throttle{Bandwidth: true, Until: time.Now().Add(time.Hour)}, true
	})
	for i := 1; i <= plans.ThrottleRule.Burst; i++ {
		resp, body := fwdDo(t, hubURL, "GET", polHost, "/", "", nil)
		if resp.StatusCode != http.StatusOK || string(body) != "ok" {
			t.Fatalf("GET %d: %d %q, want the app's 200 within the plan throttle's burst of %d", i, resp.StatusCode, body, plans.ThrottleRule.Burst)
		}
	}
	resp, body := fwdDo(t, hubURL, "GET", polHost, "/", "", nil)
	wantHubRefusal(t, resp, string(body), "a GET past the plan throttle's burst")
	if gets, _ := app.counts(); gets != plans.ThrottleRule.Burst {
		t.Fatalf("the app saw %d requests, want %d: the refused one never crosses the tunnel", gets, plans.ThrottleRule.Burst)
	}
}

// TestForwardPlanThrottleExemptsTheTunnelAtTheBox (deferred minor, Task 5):
// the fleet box keeps exempting what arrives over the tunnel from the plan
// throttle (planThrottleOf's fromTunnel), so a throttle the box holds for
// the account does not judge the hub's forwarded requests a second time. The
// hub holds none here: every request past the rule's burst still reaches the
// app.
func TestForwardPlanThrottleExemptsTheTunnelAtTheBox(t *testing.T) {
	hubURL, _, box, app := policySceneRates(t, polWideRate, polWideRate)
	box.SetPlanThrottleFor(func(rt registry.Route) (plans.Throttle, bool) {
		if rt.Account != fwdOwner {
			return plans.Throttle{}, false
		}
		return plans.Throttle{Bandwidth: true, Until: time.Now().Add(time.Hour)}, true
	})
	n := plans.ThrottleRule.Burst + 5
	for i := 1; i <= n; i++ {
		resp, body := fwdDo(t, hubURL, "GET", polHost, "/", "", nil)
		if resp.StatusCode != http.StatusOK || string(body) != "ok" {
			t.Fatalf("GET %d: %d %q, want the app's 200: the box must not plan-throttle a tunneled request", i, resp.StatusCode, body)
		}
	}
	if gets, _ := app.counts(); gets != n {
		t.Fatalf("the app saw %d requests, want %d", gets, n)
	}
}

// TestForwardUpgradeCloseCancelsTheRequest (deferred minor, Task 5):
// CloseAccountUpgrades does not only count a forward row's tracked upgrade,
// it cancels the context of the request it tracked, which is what ends the
// proxied connection. Driven directly.
func TestForwardUpgradeCloseCancelsTheRequest(t *testing.T) {
	_, hub, _, _ := policyScene(t)
	hub.SetPlanGovernedFor(func(rt registry.Route) bool { return rt.Account == fwdOwner })
	up := hub.current()[polHost]
	if !up.route.IsForward() {
		t.Fatalf("the hub's row for %s is %+v, want its forward row", polHost, up.route)
	}
	req, err := http.NewRequest("GET", "http://"+polHost+"/socket", nil)
	if err != nil {
		t.Fatal(err)
	}
	tracked, done := hub.trackUpgrade(req, up)
	defer done()
	if tracked.Context().Err() != nil {
		t.Fatalf("the tracked request is done before any close: %v", tracked.Context().Err())
	}
	if n := hub.CloseAccountUpgrades(fwdOwner); n != 1 {
		t.Fatalf("CloseAccountUpgrades(%q) = %d, want 1", fwdOwner, n)
	}
	if err := tracked.Context().Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("after CloseAccountUpgrades the tracked request's context is %v, want canceled", err)
	}
	if req.Context().Err() != nil {
		t.Fatal("CloseAccountUpgrades cancelled the caller's own context, not the tracked one")
	}
}
