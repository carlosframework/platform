package edge

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/reqrec"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

type memRecorder struct {
	resp  []reqrec.Response
	match []reqrec.Match
}

func (m *memRecorder) Response(x reqrec.Response) { m.resp = append(m.resp, x) }
func (m *memRecorder) Match(x reqrec.Match)       { m.match = append(m.match, x) }

// A 404 the app itself answered reaches the recorder from the observer
// defer, with the path and raw query split as the request carried them.
func TestRecordsSeeAppNotFound(t *testing.T) {
	e := edgeWithBackend(t, http.NotFoundHandler())
	rec := &memRecorder{}
	e.EnableRequestRecords(rec)
	req := httptest.NewRequest("GET", "http://app.test/wp-login.php?x=1", nil)
	e.ServeHTTP(httptest.NewRecorder(), req)
	if len(rec.resp) != 1 || rec.resp[0].Status != 404 || rec.resp[0].Path != "/wp-login.php" || rec.resp[0].RawQuery != "x=1" || !rec.resp[0].WokeKnown {
		t.Fatalf("got %+v", rec.resp)
	}
}

// The edge leaves When unset: the recorder stamps it with its own clock, so
// one clock decides which minute a request lands in.
func TestRecordsLeaveWhenToTheRecorder(t *testing.T) {
	e := edgeWithBackend(t, http.NotFoundHandler())
	rec := &memRecorder{}
	e.EnableRequestRecords(rec)
	e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://app.test/x", nil))
	rt := registry.Route{Host: "app.test", App: "shop"}
	e.recordMatch(rt, httptest.NewRequest("GET", "http://app.test/.env", nil), reqrec.KindBlock, reqrec.TierHard, "dotenv", "", 404)
	if len(rec.resp) != 1 || !rec.resp[0].When.IsZero() || len(rec.match) != 1 || !rec.match[0].When.IsZero() {
		t.Fatalf("resp %+v match %+v", rec.resp, rec.match)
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

// recordMatch seals its reference code with the mesh key, so the code it
// hands back verifies against that key and is the one the match carries.
func TestRecordMatchReturnsSealedCode(t *testing.T) {
	e, _, key := proofEdge(t, true)
	rec := &memRecorder{}
	e.EnableRequestRecords(rec)
	rt := registry.Route{Host: "app.test", App: "shop"}
	rt.Environment = "staging"
	code := e.recordMatch(rt, httptest.NewRequest("GET", "http://app.test/.env", nil), reqrec.KindBlock, reqrec.TierHard, "dotenv", "", 404)
	r, err := reqrec.ParseRef(code, key)
	if err != nil || !r.Verified || len(rec.match) != 1 || rec.match[0].Ref != code {
		t.Fatalf("code %q: %+v %v; matches %d", code, r, err, len(rec.match))
	}
	if rec.match[0].Environment != "staging" {
		t.Fatalf("environment %q, want the route's", rec.match[0].Environment)
	}
}

// With recording off, recordMatch still hands back a code: the block page
// shows it whether or not anything was written. With no home map there is no
// mesh key, so the code is unsealed rather than missing.
func TestRecordMatchCodeWithoutRecorder(t *testing.T) {
	e, _, _ := proofEdge(t, false)
	rt := registry.Route{Host: "app.test", App: "shop"}
	code := e.recordMatch(rt, httptest.NewRequest("GET", "http://app.test/.env", nil), reqrec.KindBlock, reqrec.TierHard, "dotenv", "", 404)
	if r, err := reqrec.ParseRef(code); err != nil || r.Sealed || r.Tier != reqrec.TierHard {
		t.Fatalf("code %q: %+v %v", code, r, err)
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
