package edge

// Deferred deliveries and the edge-rules invariant (#1689 R3 I1): a held
// leg or a far-cache delivery serves only while the route and app it was
// admitted under are still the published ones for its host, and that app's
// rules are confirmed and empty (deferredDeliveryAllowed). The guard test
// that every such site asks it is deferred_guard_test.go.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// A Range request that leads a cold far fill waits for the entry without
// writing anything. Rules published for the owner while it waits send it
// to the home as an ordinary hop when the fill is done, never to the entry
// (R3 P1-1).
func TestFarRangeLeaderRechecksOwnerEdgeRules(t *testing.T) {
	first, started, hold, release := fillGate()
	s := newFarScene(t, func(w http.ResponseWriter, r *http.Request) {
		if first() {
			close(started)
			hold()
		}
		assetOK(laBody)(w, r)
	})
	t.Cleanup(release)
	s.e.EnableEdgeRules(nil)
	farRulesRow(t, s, rulesEmpty)
	leader := s.async(s.req(http.MethodGet, "/assets/app.js", "Range", "bytes=0-6"))
	<-started
	farRulesRow(t, s, `{"schema":1,"headers":[],"paths":["/assets"]}`)
	homeSaw := s.rec.get().n
	release()
	var rec *httptest.ResponseRecorder
	select {
	case rec = <-leader:
	case <-time.After(5 * time.Second):
		t.Fatal("the Range leader was never answered")
	}
	if got := rec.Header().Get("Carlos-Cache"); got == "miss" || got == "hit" {
		t.Fatalf("the Range leader was served the entry (Carlos-Cache %q, %d %q) after its owner's rules were published", got, rec.Code, rec.Body.String())
	}
	seen := s.rec.get()
	if seen.n != homeSaw+1 || seen.fill != "" || seen.header.Get("Range") != "bytes=0-6" {
		t.Fatalf("the home saw %d more request(s) (fill %q, Range %q), want the leader forwarded as an ordinary hop with its Range",
			seen.n-homeSaw, seen.fill, seen.header.Get("Range"))
	}
	if n, b, ok := s.row(); ok {
		t.Fatalf("this edge metered %d request(s), %d byte(s) for a leader it forwarded", n, b)
	}
}

// A held stream's legs go to the backend it was admitted for. When a
// reload reassigns its host to another app with empty rules, or removes
// the host, while the original app gains rules, the next leg is not
// opened: the stream ends, though the reload has not yet swept the held
// set (R3 P1-2).
func TestHeldLegEndsWhenHostReassignedOrRemoved(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, reg *registry.Registry, addr string)
	}{
		{"reassigned", func(t *testing.T, reg *registry.Registry, addr string) {
			setRules(t, reg, "other", rulesEmpty)
			rt := heldRoute(addr)
			rt.Account, rt.App = rulesAcct, "other"
			if err := reg.Upsert(rt); err != nil {
				t.Fatal(err)
			}
		}},
		{"removed", func(t *testing.T, reg *registry.Registry, _ string) {
			if err := reg.Delete(heldTestHost); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, reg, front, up, legs, ends := heldRulesScene(t)
			resp := dispatchDo(t, front, http.MethodGet, heldTestHost, "/live?carlos_hold=1", sseAccept, nil)
			if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
				t.Fatalf("held stream: status %d Content-Type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
			}
			ended := heldRulesBody(resp)
			for i := range 3 {
				select {
				case <-legs:
				case <-time.After(5 * time.Second):
					t.Fatalf("only %d leg(s) in 5s, want legs reopening", i)
				}
			}
			published, sweep := make(chan struct{}), make(chan struct{})
			var swept sync.Once
			letSweep := func() { swept.Do(func() { close(sweep) }) }
			t.Cleanup(letSweep)
			e.hooks = &reloadHooks{afterPublish: func(uint64) error {
				close(published)
				<-sweep
				return nil
			}}
			tc.change(t, reg, up.addr())
			setRules(t, reg, "web", rulesTito)
			reloaded := make(chan error, 1)
			go func() { reloaded <- e.Reload() }()
			<-published
			atPublish := up.hits.Load()
			select {
			case <-ended:
			case <-time.After(3 * time.Second):
				t.Fatalf("the stream is still open 3s after its host was %s (%d leg(s) since)", tc.name, up.hits.Load()-atPublish)
			}
			if n := up.hits.Load() - atPublish; n > 1 {
				t.Fatalf("%d leg(s) opened after the reload published, want at most the one in flight", n)
			}
			if r := <-ends; r != heldCloseUnmanaged {
				t.Fatalf("close reason %v, want unmanaged", r)
			}
			letSweep()
			if err := <-reloaded; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A sleeping app whose rules are published between a held request's
// admission and its registration is never held: its stream is not started,
// no event stream is held open for it and no leg is admitted. The browser
// gets the empty closing stream at once and reconnects through admission
// (R3 P2, held-stream registration).
func TestEdgeRulesSleepingAppRulesBeforeRegistrationIsNotHeld(t *testing.T) {
	up := newDispatchUpstream(t, okUpstream)
	act := &scriptActivator{}
	act.asleep.Store(true)
	cfg := heldTestConfig()
	cfg.MaxHold = 30 * time.Second
	rt := heldRoute(up.addr())
	rt.Account = rulesAcct
	e, reg, front := newDispatchEdge(t, act, cfg, rt)
	ends := make(chan heldCloseReason, 4)
	e.held.onFinish = func(_ string, r heldCloseReason) { ends <- r }
	setRules(t, reg, rt.App, rulesEmpty)
	e.EnableEdgeRules(nil)

	reached, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { closeOnce(resume) })
	e.held.beforeRegister = func() {
		once.Do(func() {
			close(reached)
			<-resume
		})
	}
	type result struct {
		resp *http.Response
		body string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodGet, front.URL+"/live?carlos_hold=1", nil)
		req.Host = heldTestHost
		req.Header.Set("Accept", "text/event-stream")
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			done <- result{err: err}
			return
		}
		got, err := readFor(resp.Body, 3*time.Second)
		resp.Body.Close()
		if err == io.EOF {
			err = nil
		}
		done <- result{resp: resp, body: got, err: err}
	}()
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("the request never reached registration")
	}
	setRules(t, reg, rt.App, rulesTito)
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	closeOnce(resume)
	res := <-done
	if res.err != nil {
		t.Fatalf("the stream registered after the rules changed did not end: body %q, %v", res.body, res.err)
	}
	if strings.Contains(res.body, ": ping") || res.body != "" {
		t.Fatalf("got body %q, want the empty closing stream: an app with rules was held", res.body)
	}
	if r := <-ends; r != heldCloseUnmanaged {
		t.Fatalf("close reason %v, want unmanaged", r)
	}
	if n := act.admits.Load(); n != 0 {
		t.Fatalf("%d leg(s) admitted for an app with rules", n)
	}
	if hs := e.held.hosts(); len(hs) != 0 {
		t.Fatalf("held streams for %v", hs)
	}
}

// An unconfirmed row on an armed edge (#1689 R3 I2): its app's requests are
// admitted under it as under any loaded row, but neither optimization
// takes it. The far catch forwards its owner to the home, and a held leg
// for it is refused, until the row is confirmed.
func TestEdgeRulesUnconfirmedRowIsPendingForDeferredDelivery(t *testing.T) {
	unconfirmed := func(t *testing.T, reg *registry.Registry, acct, app string) {
		t.Helper()
		if err := reg.SetEdgeRules(context.Background(), registry.EdgeRulesRow{Account: acct, App: app, Rules: []byte(rulesEmpty), Unconfirmed: true}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("routed request admitted, held leg refused", func(t *testing.T) {
		sock, seen := rulesBackend(t)
		reg := openReg(t)
		rt := rulesRoute(rulesHost, "site", sock)
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
		unconfirmed(t, reg, rulesAcct, "site")
		e, srv := rulesEdge(t, reg, nil)
		e.EnableEdgeRules(nil)
		resp, body := rulesDo(t, srv.URL, http.MethodGet, rulesHost, "/", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("request to an app with an unconfirmed row: %d %q, want it admitted", resp.StatusCode, body)
		}
		if hits, _, _, _ := seen.get(); hits != 1 {
			t.Fatalf("the app saw %d request(s), want 1", hits)
		}
		if e.deferredDeliveryAllowed(rt, false) {
			t.Fatal("a held leg was allowed for an app whose row is unconfirmed")
		}
		setRules(t, reg, "site", rulesEmpty)
		if err := e.Reload(); err != nil {
			t.Fatal(err)
		}
		if !e.deferredDeliveryAllowed(rt, false) {
			t.Fatal("a held leg was refused for an app whose row is confirmed and empty")
		}
	})

	t.Run("far owner forwarded", func(t *testing.T) {
		s := newFarScene(t, assetOK(laBody))
		wantCache(t, s.get(t, "/assets/app.js"), "miss")
		s.e.EnableEdgeRules(nil)
		unconfirmed(t, s.e.reg, release.RouteAccount(registry.Route{Account: "abc"}), "shop")
		if err := s.e.Reload(); err != nil {
			t.Fatal(err)
		}
		homeSaw := s.rec.get().n
		rec := s.get(t, "/assets/app.js")
		if rec.Header().Get("Carlos-Cache") == "hit" || rec.Body.String() != laBody {
			t.Fatalf("owner with an unconfirmed row: %d %q Carlos-Cache %q, want the home's answer", rec.Code, rec.Body.String(), rec.Header().Get("Carlos-Cache"))
		}
		if seen := s.rec.get(); seen.n != homeSaw+1 || seen.fill != "" {
			t.Fatalf("the home saw %d more request(s) (fill %q), want an ordinary hop", seen.n-homeSaw, seen.fill)
		}
		farRulesRow(t, s, rulesEmpty)
		wantCache(t, s.get(t, "/assets/app.js"), "hit")
	})
}

// The hub never forwards a hold marker for an app whose rules are not
// confirmed empty (#1689 R3 I3, R3 P1-3). A fleet forward row is served
// over a reverse channel (viaTunnel), where the marker used to pass
// untouched for the box to classify: the box could then hold the app's
// stream, leg after leg, without coming back to the hub's admission.
func TestHubStripsHoldMarkerUnlessRulesConfirmedEmpty(t *testing.T) {
	const host = "shop.example.com"
	var mu sync.Mutex
	var boxQueries []string
	box := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		boxQueries = append(boxQueries, r.URL.RawQuery)
		mu.Unlock()
		io.WriteString(w, "ok")
	})
	fwd := forwardRow(host, "home", fwdOwner)
	hubURL, hub, _ := forwardHubAndBox(t, []registry.Route{fwd}, nil, box)
	if up, ok := hub.lookupUpstream(host); !ok || !up.viaTunnel {
		t.Fatalf("precondition: the hub serves %s over a reverse channel (found %v)", host, ok)
	}
	acct := release.RouteAccount(fwd)
	set := func(body string, unconfirmed bool) {
		t.Helper()
		if err := hub.reg.SetEdgeRules(context.Background(), registry.EdgeRulesRow{Account: acct, App: fwd.App, Rules: []byte(body), Unconfirmed: unconfirmed}); err != nil {
			t.Fatal(err)
		}
		if err := hub.Reload(); err != nil {
			t.Fatal(err)
		}
	}
	boxSaw := func(what string) string {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, hubURL+"/live?a=1&carlos_hold=1", nil)
		req.Host = host
		req.Header.Set("Accept", "text/event-stream")
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(body) != "ok" {
			t.Fatalf("%s: %d %q, want the box's answer", what, resp.StatusCode, body)
		}
		mu.Lock()
		defer mu.Unlock()
		return boxQueries[len(boxQueries)-1]
	}

	set(rulesEmpty, false)
	hub.EnableEdgeRules(nil)
	if q := boxSaw("confirmed empty rules"); q != "a=1&carlos_hold=1" {
		t.Fatalf("confirmed empty rules: the box saw %q, want the marker passed on", q)
	}
	set(rulesTito, false)
	if q := boxSaw("rules"); q != "a=1" {
		t.Fatalf("an app with rules: the box saw %q, want the marker stripped", q)
	}
	set(rulesEmpty, true)
	if q := boxSaw("unconfirmed row"); q != "a=1" {
		t.Fatalf("an unconfirmed row: the box saw %q, want the marker stripped", q)
	}
}

// closeOnce closes c unless it is already closed.
func closeOnce(c chan struct{}) {
	select {
	case <-c:
	default:
		close(c)
	}
}
