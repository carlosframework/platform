package edge

// The fair share over the sending edge's backhaul slots (#358): while a
// destination box's slots are at least half taken, one client cannot take
// more than backhaulClientShare of them.

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const (
	shareClientA = "203.0.113.1"
	shareClientB = "203.0.113.2"
)

// shareScene is a sending edge whose host example.com is homed on box
// "betty", fronted by a server that sets each request's peer address from
// rlPeerHeader.
type shareScene struct {
	e     *Edge
	front *httptest.Server
	home  *homeEdgeRecord
	eip   string
}

func newShareScene(t *testing.T, mode RateMode) *shareScene {
	t.Helper()
	e, m, _ := hopEdge(t, "annie", "local.test")
	e.rateMode = mode
	// The arithmetic below is a cap of 64 (half is 32); pinned so the
	// tests read the same whatever the default.
	backhaulCap(t, 64)
	rec, eip := fakeHomeEdge(t, nil)
	homedOn(t, m, "betty", eip, "example.com")
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := r.Header.Get(rlPeerHeader); p != "" {
			r.Header.Del(rlPeerHeader)
			r.RemoteAddr = net.JoinHostPort(p, "40000")
		}
		e.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	return &shareScene{e: e, front: front, home: rec, eip: eip}
}

// get sends one request for example.com from peer and reads the answer.
func (s *shareScene) get(t *testing.T, peer string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, s.front.URL+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "example.com"
	req.Header.Set(rlPeerHeader, peer)
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := rlClient.Do(req)
	if err != nil {
		t.Fatalf("GET from %s: %v", peer, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(b)
}

// hold takes n slots toward betty for peer, failing the test if any is
// refused, and gives them back when the test ends.
func (s *shareScene) hold(t *testing.T, peer string, n int) {
	t.Helper()
	key := ""
	if peer != "" {
		key = peer + "/32"
	}
	for i := 0; i < n; i++ {
		release, ok, shed := s.e.backhaulAcquire("betty", keyed(key))
		if !ok || shed {
			t.Fatalf("holding slot %d for %q: ok=%v shed=%v", i+1, peer, ok, shed)
		}
		t.Cleanup(release)
	}
}

func (s *shareScene) inflight() int64 {
	v, ok := s.e.backhaulInflight.Load("betty")
	if !ok {
		return 0
	}
	return v.(*atomic.Int64).Load()
}

func TestBackhaulShareShedsHeavyClient(t *testing.T) {
	s := newShareScene(t, RateEnforce)
	buf := captureLog(t)
	s.hold(t, shareClientA, 32) // the 32nd is admitted: 31 were held before it

	resp, body := s.get(t, shareClientA)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("A's 33rd: status = %d, want 429", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q, want 1", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if body != rateLimitBody {
		t.Fatalf("body = %q, want the rate-limit body", body)
	}
	if n := s.home.get().n; n != 0 {
		t.Fatalf("the home edge saw %d request(s), want none: a refused hop must not dial", n)
	}
	if got := s.inflight(); got != 32 {
		t.Fatalf("box count = %d after the refusal, want 32: the refusal must roll its increment back", got)
	}
	if !strings.Contains(buf.String(), "refused") {
		t.Fatalf("no refusal logged: %s", buf.String())
	}

	resp, body = s.get(t, shareClientB)
	if resp.StatusCode != http.StatusOK || body != homeEdgeBody {
		t.Fatalf("B: status = %d body = %q, want the home edge's 200: another client is not shed", resp.StatusCode, body)
	}
}

func TestBackhaulShareQuietAdmitsHeavyClient(t *testing.T) {
	s := newShareScene(t, RateEnforce)
	s.hold(t, shareClientA, 31)

	resp, body := s.get(t, shareClientA)
	if resp.StatusCode != http.StatusOK || body != homeEdgeBody {
		t.Fatalf("status = %d body = %q, want 200: 31 slots held is under half of 64", resp.StatusCode, body)
	}
}

func TestBackhaulSaturationUnchanged(t *testing.T) {
	s := newShareScene(t, RateEnforce)
	s.hold(t, "", 64) // unkeyed, so the share plays no part

	resp, _ := s.get(t, shareClientA)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want the existing 503 at 64 slots", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != "2" {
		t.Fatalf("Retry-After = %q, want 2", got)
	}
	if got := s.inflight(); got != 64 {
		t.Fatalf("box count = %d, want 64", got)
	}
}

// A heavy client at saturation is still told the box is full, not that it is
// using too much: the cap is checked before the share.
func TestBackhaulSaturationBeatsShare(t *testing.T) {
	s := newShareScene(t, RateEnforce)
	s.hold(t, shareClientA, 32)
	s.hold(t, "", 32)

	resp, _ := s.get(t, shareClientA)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}
}

func TestBackhaulShareObserveOnlyLogs(t *testing.T) {
	s := newShareScene(t, RateObserve)
	buf := captureLog(t)
	s.hold(t, shareClientA, 32)

	resp, body := s.get(t, shareClientA)
	if resp.StatusCode != http.StatusOK || body != homeEdgeBody {
		t.Fatalf("status = %d body = %q, want 200: observe never refuses", resp.StatusCode, body)
	}
	if !strings.Contains(buf.String(), "would refuse") {
		t.Fatalf("no \"would refuse\" line: %s", buf.String())
	}
}

func TestBackhaulShareOffTakesNoPart(t *testing.T) {
	s := newShareScene(t, RateOff)
	buf := captureLog(t)
	s.hold(t, shareClientA, 33)

	resp, _ := s.get(t, shareClientA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200: the limiter is off", resp.StatusCode)
	}
	if strings.Contains(buf.String(), "refuse") {
		t.Fatalf("off logged a refusal: %s", buf.String())
	}
}

// The edge-local door's calls are the box's own traffic and never shed. The
// door reaches backhaulTo directly (serveDoor), so the test does too.
func TestBackhaulShareDoorExempt(t *testing.T) {
	s := newShareScene(t, RateEnforce)
	s.hold(t, shareClientA, 32)

	req := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	req.RemoteAddr = net.JoinHostPort(shareClientA, "40000")
	req = req.WithContext(context.WithValue(req.Context(), doorCallerKey{}, doorCaller{Account: "shop", App: "web"}))
	rec := httptest.NewRecorder()
	if !s.e.backhaulTo(rec, req, "example.com", s.eip, "betty", backhaulOwner{}) {
		t.Fatal("backhaulTo declined the request")
	}
	if rec.Code != http.StatusOK || rec.Body.String() != homeEdgeBody {
		t.Fatalf("door caller: status = %d body = %q, want 200: a door caller is never shed", rec.Code, rec.Body.String())
	}
}

// A slot's share and its box count both come back, once, whatever the
// release order and however often release is called.
func TestBackhaulShareReleaseGivesBothBack(t *testing.T) {
	e, _, _ := hopEdge(t, "annie", "local.test")
	e.rateMode = RateEnforce
	var rels []func()
	for i := 0; i < 8; i++ {
		rel, ok, shed := e.backhaulAcquire("betty", keyed("198.51.100.7/32"))
		if !ok || shed {
			t.Fatalf("slot %d: ok=%v shed=%v", i+1, ok, shed)
		}
		rels = append(rels, rel)
	}
	for _, rel := range rels {
		rel()
		rel()
	}
	if v, _ := e.backhaulInflight.Load("betty"); v.(*atomic.Int64).Load() != 0 {
		t.Fatalf("box count = %d after every release, want 0", v.(*atomic.Int64).Load())
	}
	sv, _ := e.backhaulShares.Load("betty")
	if got := sv.(interface{ Held(string) int }).Held("198.51.100.7/32"); got != 0 {
		t.Fatalf("client still holds %d slot(s) after every release", got)
	}
}

// Concurrent clients never push the box over its cap, and everything is
// given back; run under -race.
func TestBackhaulShareConcurrent(t *testing.T) {
	e, _, _ := hopEdge(t, "annie", "local.test")
	e.rateMode = RateEnforce
	var wg sync.WaitGroup
	for c := 0; c < 8; c++ {
		key := "203.0.113." + string(rune('1'+c)) + "/32"
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				if rel, ok, _ := e.backhaulAcquire("betty", keyed(key)); ok {
					if v, _ := e.backhaulInflight.Load("betty"); v.(*atomic.Int64).Load() > backhaulMaxInflight.Load() {
						t.Error("box count over the cap")
					}
					rel()
				}
			}
		}()
	}
	wg.Wait()
	if v, _ := e.backhaulInflight.Load("betty"); v.(*atomic.Int64).Load() != 0 {
		t.Fatalf("box count = %d at rest, want 0", v.(*atomic.Int64).Load())
	}
}

// keyed is a visitor with a fair-share key and nothing else, outside the
// crawler lane.
func keyed(key string) hopVisitor { return hopVisitor{key: key, client: key} }
