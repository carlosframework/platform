package edge

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/reqrec"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

type memRecorder struct {
	resp  []reqrec.Response
	match []reqrec.Match
	trips []reqrec.Trip
}

func TestRecordsAndErrorsSkipServedDemo(t *testing.T) {
	e, rt, c := demoTrafficFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	rec, sink := &memRecorder{}, &memErrSink{}
	e.EnableRequestRecords(rec)
	e.EnableErrors(sink)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest("GET", "https://"+rt.Host+"/", nil))
	if w.Code != 500 || c.requests != 1 {
		t.Fatalf("demo request was not served: %d, counted %d", w.Code, c.requests)
	}
	if len(rec.resp)+len(rec.match)+len(rec.trips) != 0 || len(sink.snap()) != 0 {
		t.Fatalf("demo recorded: %+v, errors %+v", rec, sink.snap())
	}
}

func TestRecordsAndErrorsDemoGuards(t *testing.T) {
	e := &Edge{demo: demo.Config{Domain: "demo.example.com"}}
	ordinary := registry.Route{Host: "app.example.com", App: "web", Account: "shop"}
	check := func(rt registry.Route, host string, want int) {
		t.Helper()
		rec, sink := &memRecorder{}, &memErrSink{}
		e.EnableRequestRecords(rec)
		e.EnableErrors(sink)
		r := httptest.NewRequest("GET", "https://"+host+"/", nil)
		r.Host = host
		e.observeRecords(rt, false, r, &countingWriter{status: 500}, nil)
		e.emitEdgeError(rt, false, r, 500, "")
		if len(rec.resp) != want || len(rec.match)+len(rec.trips) != 0 || len(sink.snap()) != want {
			t.Fatalf("route %+v request host %q: records %+v, errors %+v; want %d each", rt, host, rec, sink.snap(), want)
		}
		e.burst, _ = burstTestLimiter()
		r.RemoteAddr = "203.0.113.7:12345"
		for i := 0; i < burstThreshold; i++ {
			e.noteBurst(rt, r, 404, &outcome{guard: e.newGuardState(rt)})
		}
		if _, _, cooling := e.burst.cooling(burstClientA); !cooling || len(rec.trips) != want {
			t.Fatalf("host %q: cooling=%v, trips=%d; want cooling with %d trips", host, cooling, len(rec.trips), want)
		}
	}
	check(ordinary, ordinary.Host, 1)
	for _, rt := range []registry.Route{
		{Host: ordinary.Host, App: "web", Account: "shop", DemoID: "x"},
		{Host: ordinary.Host, App: "web", Account: "shop", DemoHost: "h"},
		{Host: ordinary.Host, App: "web", Account: "shop", DemoLifetime: "l"},
		{Host: ordinary.Host, App: "web", Account: "shop", DemoExpiresAt: 1},
	} {
		check(rt, ordinary.Host, 0)
	}
	for _, host := range []string{"plucky-coral-60.demo.example.com", "Plucky-Coral-60.Demo.Example.com.", "plucky-coral-60.demo.example.com:443", "demo.example.com"} {
		rt := ordinary
		rt.Host = host
		check(rt, ordinary.Host, 0)
		check(ordinary, host, 0)
	}
	check(ordinary, ordinary.Host, 1)
}

func (m *memRecorder) Response(x reqrec.Response) { m.resp = append(m.resp, x) }
func (m *memRecorder) Match(x reqrec.Match)       { m.match = append(m.match, x) }

// A 404 the app itself answered reaches the recorder from the observer
// defer, with the path and raw query split as the request carried them.
func TestRecordsSeeAppNotFound(t *testing.T) {
	e := edgeWithBackend(t, http.NotFoundHandler())
	rec := &memRecorder{}
	e.EnableRequestRecords(rec)
	req := httptest.NewRequest("GET", "http://app.test/old-page.html?x=1", nil)
	e.ServeHTTP(httptest.NewRecorder(), req)
	if len(rec.resp) != 1 || rec.resp[0].Status != 404 || rec.resp[0].Path != "/old-page.html" || rec.resp[0].RawQuery != "x=1" || !rec.resp[0].WokeKnown {
		t.Fatalf("got %+v", rec.resp)
	}
}

// The edge leaves When unset, on a plain response and on a match alike: the
// recorder stamps it with its own clock, so one clock decides which minute a
// request lands in. A match also carries the route's environment as it was
// when the request was served, as a plain response does.
func TestRecordsLeaveWhenToTheRecorder(t *testing.T) {
	e := edgeWithBackend(t, http.NotFoundHandler())
	if err := e.reg.SetEnvironment("app.test", "staging"); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	e.guard = guardBlock
	rec := &memRecorder{}
	e.EnableRequestRecords(rec)
	e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://app.test/x", nil))
	e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://app.test/.env", nil))
	if len(rec.resp) != 1 || !rec.resp[0].When.IsZero() || len(rec.match) != 1 || !rec.match[0].When.IsZero() {
		t.Fatalf("resp %+v match %+v", rec.resp, rec.match)
	}
	if rec.match[0].Environment != "staging" {
		t.Fatalf("environment %q, want the route's", rec.match[0].Environment)
	}
}

// The hub that forwarded a request over the tunnel records it; the box it
// was delivered to must not record it a second time.
func TestRecordsSkipTunnelDelivered(t *testing.T) {
	e := edgeWithBackend(t, http.NotFoundHandler())
	rec := &memRecorder{}
	e.EnableRequestRecords(rec)
	h := tunnelclient.Mark(e)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://app.test/x", nil))
	if len(rec.resp) != 0 {
		t.Fatalf("tunnel-delivered request recorded %d times", len(rec.resp))
	}
}

// mintRef seals its reference code with the mesh key, so the code verifies
// against that key and names the tier and rule it was minted for.
func TestMintRefSealed(t *testing.T) {
	e, _, key := proofEdge(t, true)
	code := e.mintRef(reqrec.TierHard, "hard.secrets.env")
	r, err := reqrec.ParseRef(code, key)
	if err != nil || !r.Verified || r.Tier != reqrec.TierHard || r.RuleHash != reqrec.RuleHash("hard.secrets.env") {
		t.Fatalf("code %q: %+v %v", code, r, err)
	}
}

// With no home map there is no mesh key, so mintRef hands back an unsealed
// code rather than none: the block page shows one either way, and whether
// anything is recorded does not change it.
func TestMintRefUnsealed(t *testing.T) {
	e, _, _ := proofEdge(t, false)
	code := e.mintRef(reqrec.TierHard, "hard.secrets.env")
	if r, err := reqrec.ParseRef(code); err != nil || r.Sealed || r.Tier != reqrec.TierHard {
		t.Fatalf("code %q: %+v %v", code, r, err)
	}
}

// In block mode with recording off, the visitor still gets the block page
// and its code: the page does not depend on whether anything was written.
func TestGuardBlockWithoutRecorder(t *testing.T) {
	e := edgeWithBackend(t, http.NotFoundHandler())
	e.guard = guardBlock
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest("GET", "http://app.test/.env", nil))
	code := w.Header().Get("X-Carlos-Ref")
	if r, err := reqrec.ParseRef(code); w.Code != 404 || err != nil || r.Tier != reqrec.TierHard {
		t.Fatalf("%d, code %q: %+v %v", w.Code, code, r, err)
	}
}

// wakingActivator answers every request as an activator that woke the
// instance for it would: MarkWoke, the call internal/activator's begin makes
// for the request that starts a wake, then the app's answer.
type wakingActivator struct{}

func (wakingActivator) ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) bool {
	MarkWoke(r)
	w.WriteHeader(http.StatusOK)
	return true
}
func (wakingActivator) RetireExcept(map[string]bool) {}
func (wakingActivator) AdmitHeldLeg(context.Context, registry.Route) (HeldLeg, error) {
	return nil, errors.New("asleep")
}
func (wakingActivator) HeldAdmissible(string) bool   { return false }
func (wakingActivator) SetHeldWakeHook(func(string)) {}

// What the activator marks on the request reaches that request's record.
func TestRecordsCarryTheWake(t *testing.T) {
	reg := openReg(t)
	rt := registry.Route{Host: "sleepy.example.com", Kind: "instance", Socket: t.TempDir() + "/x.sock", Status: "ready", Hibernate: true, App: "web"}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, wakingActivator{})
	if err != nil {
		t.Fatal(err)
	}
	rec := &memRecorder{}
	e.EnableRequestRecords(rec)
	e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://sleepy.example.com/", nil))
	if len(rec.resp) != 1 || !rec.resp[0].Woke || !rec.resp[0].WokeKnown || rec.resp[0].Status != 200 || rec.resp[0].App != "web" {
		t.Fatalf("got %+v", rec.resp)
	}
}

func TestEnableRequestRecordsNil(t *testing.T) {
	e := edgeWithBackend(t, http.NotFoundHandler())
	var typed *reqrec.Recorder
	e.EnableRequestRecords(typed) // typed nil must not panic on the serving path
	e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://app.test/x", nil))
	e.EnableRequestRecords(nil)
	e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://app.test/x", nil))
}

func TestReplicaRequestRecordSelection(t *testing.T) {
	h, p, rt := replicaProxyFixture(t, func(w http.ResponseWriter, r *http.Request) { panic(http.ErrAbortHandler) }, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) })
	req, _ := withOutcome(replicaDispatchRequest(t, "GET", nil))
	rec := &memRecorder{}
	e := &Edge{}
	e.EnableRequestRecords(rec)
	w := httptest.NewRecorder()
	ob := &countingWriter{ResponseWriter: w}
	replicaProxy(rt.Host, "pi", p, h).ServeHTTP(ob, req)
	e.observeRecords(rt, true, req, ob, outcomeFrom(req))
	if len(rec.resp) != 1 || rec.resp[0].SelectedBox != "box-01" || rec.resp[0].Attempts != 2 || rec.resp[0].WokeKnown {
		t.Fatalf("records: %+v", rec.resp)
	}
	legacy := requestResponse(rt, replicaDispatchRequest(t, "GET", nil), 200)
	if legacy.SelectedBox != "" || legacy.Attempts != 0 {
		t.Fatal("legacy tagged as replica")
	}
}
