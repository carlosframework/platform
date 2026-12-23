package edge

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
)

const fairShareEnv = "CARLOS_BACKHAUL_FAIR_SHARE"

func TestBackhaulFairShareSetting(t *testing.T) {
	for _, global := range []RateMode{RateOff, RateObserve, RateEnforce} {
		for _, value := range []string{"", "off", "observe", "enforce", "bad"} {
			t.Run(global.String()+"/"+value, func(t *testing.T) {
				t.Setenv("CARLOS_RATE_LIMIT", global.String())
				t.Setenv(fairShareEnv, value)
				if value == "" {
					if err := os.Unsetenv(fairShareEnv); err != nil {
						t.Fatal(err)
					}
				}
				buf := captureLog(t)
				e, _, _ := hopEdge(t, "annie")
				want, explicit := map[string]RateMode{"off": RateOff, "observe": RateObserve, "enforce": RateEnforce}[value]
				if !explicit {
					want = global
				}
				if e.rateMode != global || e.backhaulMode() != want || strings.Contains(buf.String(), fairShareEnv) != (value == "bad") {
					t.Fatalf("instance %v, forwarding %v, log %q", e.rateMode, e.backhaulMode(), buf.String())
				}
				backhaulCap(t, 4)
				backhaulStreamCap(t, 4)
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				key := e.backhaulVisitor(req).key
				if (key == "") != (want == RateOff) {
					t.Fatalf("key enabled in mode %v: %v", want, key != "")
				}
				for i := 0; i < 3; i++ {
					admit := i < 2 || want != RateEnforce
					rel, ok := e.backhaulAdmit(httptest.NewRecorder(), req, "", "dest")
					if ok != admit {
						t.Fatalf("request %d: admitted %v", i, ok)
					}
					if ok {
						t.Cleanup(rel)
					}
					rel, err := e.backhaulStreamAt101("dest", "", keyed(key))
					if (err == nil) != admit {
						t.Fatalf("stream %d: %v", i, err)
					}
					if err == nil {
						t.Cleanup(rel)
					}
				}
				got := e.BackhaulSheds()
				var counts metrics.BackhaulPoolCounts
				switch want {
				case RateObserve:
					counts.WouldRefuse = 1
				case RateEnforce:
					counts.FairShare = 1
				}
				if got.ByBox["dest"].Requests != counts || got.ByBox["dest"].Streams != counts || got.FairShare != 2*counts.FairShare || got.Requests+got.Streams != 0 {
					t.Fatalf("mode %v counts %+v, want %+v per pool", want, got, counts)
				}
			})
		}
	}
}

func TestBackhaulFairShareVisitors(t *testing.T) {
	t.Setenv("CARLOS_RATE_LIMIT", "off")
	t.Setenv(fairShareEnv, "enforce")
	e, m, _ := hopEdge(t, "annie")
	backhaulCap(t, 4)
	started := make(chan struct{}, 2)
	ctx, cancel := context.WithCancel(t.Context())
	stopHome := make(chan struct{})
	home, eip := fakeHomeEdge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/wait" {
			started <- struct{}{}
			select {
			case <-r.Context().Done():
			case <-stopHome:
			}
			return
		}
		fmt.Fprint(w, homeEdgeBody)
	}))
	homedOn(t, m, "betty", eip, "example.com")
	s := shareScene{e: e, front: peerFront(t, e), home: home}
	var wg sync.WaitGroup
	defer func() { cancel(); close(stopHome); wg.Wait() }()
	for range 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.front.URL+"/wait", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "example.com"
		req.Header.Set(rlPeerHeader, shareClientA)
		req.Header.Set("X-Forwarded-For", shareClientB)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if resp, err := rlClient.Do(req); err == nil {
				resp.Body.Close()
			}
		}()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("forwarded request did not reach home")
		}
	}
	if resp, _ := s.get(t, shareClientA); resp.StatusCode != 429 || resp.Header.Get("Retry-After") != "1" || home.get().n != 2 {
		t.Fatalf("over share: %d %v, home calls %d", resp.StatusCode, resp.Header, home.get().n)
	}
	if resp, body := s.get(t, shareClientB); resp.StatusCode != 200 || body != homeEdgeBody || home.get().n != 3 {
		t.Fatalf("unrelated visitor: %d %q", resp.StatusCode, body)
	}
	if s.inflight() != 2 {
		t.Fatalf("existing slots changed: %d", s.inflight())
	}
	cancel()
	waitFor(t, 5*time.Second, "release after cancellation", func() bool { return s.inflight() == 0 })
	if n := e.requestPool().forBox("betty").Held(shareClientA + "/32"); n != 0 {
		t.Fatalf("still holding %d after cancellation", n)
	}
}

func TestBackhaulFairShareExemptions(t *testing.T) {
	t.Setenv(fairShareEnv, "enforce")
	e, _, _ := hopEdge(t, "annie")
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "unknown"
	req.Header.Set("X-Forwarded-For", shareClientA)
	if e.backhaulVisitor(req).key != "" {
		t.Fatal("unkeyable request counted")
	}
	req.RemoteAddr = shareClientB
	if e.backhaulVisitor(req).key != shareClientB+"/32" {
		t.Fatal("key did not follow the peer")
	}
	req.RemoteAddr = "2001:db8::1"
	if e.backhaulVisitor(req).key != "2001:db8::/64" {
		t.Fatal("expected an IPv6 prefix")
	}
	saved := fromTunnel
	t.Cleanup(func() { fromTunnel = saved })
	fromTunnel = func(context.Context) bool { return true }
	if e.backhaulVisitor(req).key != "" {
		t.Fatal("tunnel request counted")
	}
}

func TestBackhaulFairShareLastSlot(t *testing.T) {
	t.Setenv(fairShareEnv, "enforce")
	e, _, _ := hopEdge(t, "annie")
	backhaulCap(t, 4)
	backhaulStreamCap(t, 4)
	for _, p := range []backhaulPool{e.requestPool(), e.streamPool()} {
		for _, key := range []string{"a", "a", "b"} {
			rel, ok, _ := e.acquirePoolSlot(p, "dest", keyed(key))
			if !ok {
				t.Fatal("expected a free slot")
			}
			t.Cleanup(rel)
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range 32 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				key := "a"
				if i == 0 {
					key = "new"
				}
				rel, ok, _ := e.acquirePoolSlot(p, "dest", keyed(key))
				if ok != (i == 0) {
					t.Errorf("%s: admission %d = %v", p.slots, i, ok)
				}
				if ok {
					t.Cleanup(rel)
				}
			}()
		}
		close(start)
		wg.Wait()
		if _, ok, shed := e.acquirePoolSlot(p, "dest", keyed("a")); ok || shed {
			t.Fatal("hard cap did not take precedence")
		}
	}
}

func TestBackhaulDestinationCountersBounded(t *testing.T) {
	e := new(Edge)
	e.backhaulShed.record("invalid/path", false, atCapacity)
	e.backhaulShed.record(shareClientA, false, wouldRefuse)
	if got := e.BackhaulSheds().ByBox; len(got) != 1 || got["(other)"].Requests.WouldRefuse != 1 || got["(other)"].Requests.Cap != 1 {
		t.Fatalf("unexpected labels: %+v", got)
	}
	e = new(Edge)
	e.backhaulShed.record("dest", false, overShare)
	snap := e.BackhaulSheds()
	for i := range maxBackhaulDestinations {
		e.backhaulShed.record(fmt.Sprintf("box-%d", i), true, atCapacity)
	}
	e.backhaulShed.record("dest", false, wouldRefuse)
	got := e.BackhaulSheds()
	other := got.ByBox["(other)"]
	if len(snap.ByBox) != 1 || snap.ByBox["dest"].Requests.WouldRefuse != 0 || len(got.ByBox) != maxBackhaulDestinations+1 ||
		got.ByBox["dest"].Requests.WouldRefuse != 1 || other.Streams.Cap != 1 ||
		got.Streams != maxBackhaulDestinations || got.Requests != 0 || got.FairShare != 1 {
		t.Fatalf("snapshot %+v, final counts %+v", snap, got)
	}
}
